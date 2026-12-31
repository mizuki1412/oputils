package mod_agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gorilla/websocket"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
)

// mock 中心的文件传输实现：终端既可以被中心拉取文件，也可以接收中心推送的文件。
// 传输帧与 agent 侧共用 mod_agent/fileproto.go 的格式。
//
// 拉取流程：中心下发 file.pull 指令（带 transfer ID）→ 终端按该 ID 发头帧/数据帧/结束帧 → 中心收齐。
// 推送流程：中心下发 file.push 指令（带 transfer ID 与落地路径）→ 中心按该 ID 发签名头帧/数据帧/结束帧 → 终端落地。

// PullFile 从节点拉取文件内容（终端→中心方向），返回文件字节与摘要。
func (m *MockCenter) PullFile(ctx context.Context, nodeID, remotePath string) ([]byte, string, error) {
	node, err := m.getNode(nodeID)
	if err != nil {
		return nil, "", err
	}
	id := newTransferID()
	key := TransferIDHex(id)
	waiter := &mockPullWaiter{done: make(chan struct{})}
	node.transferMu.Lock()
	if node.pullWaiters == nil {
		node.pullWaiters = map[string]*mockPullWaiter{}
	}
	node.pullWaiters[key] = waiter
	node.transferMu.Unlock()
	defer func() {
		node.transferMu.Lock()
		delete(node.pullWaiters, key)
		node.transferMu.Unlock()
	}()

	// 通过指令触发终端发送：file.pull 带 transfer 与远端路径
	if _, err := m.SendCmd(ctx, CmdRequest{
		NodeID:   nodeID,
		Action:   ActionFilePull,
		Params:   map[string]any{"path": remotePath, "transfer": key},
		IssuedBy: "mock.operator",
	}); err != nil {
		return nil, "", err
	}

	select {
	case <-waiter.done:
		if waiter.err != nil {
			return nil, "", waiter.err
		}
		return waiter.content, waiter.sum, nil
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}

// PushFile 把本地文件推送到节点（中心→终端方向），返回落地路径与摘要。
func (m *MockCenter) PushFile(ctx context.Context, nodeID, localPath, remotePath string) (string, string, error) {
	node, err := m.getNode(nodeID)
	if err != nil {
		return "", "", err
	}
	content, err := os.ReadFile(localPath)
	if err != nil {
		return "", "", fmt.Errorf("读取本地文件失败: %w", err)
	}
	sum := sha256.Sum256(content)
	id := newTransferID()
	key := TransferIDHex(id)

	// 先下发指令，终端据此校验本地白名单并进入等待。
	// 不能等待指令结果：终端会阻塞在等待数据帧上，必须先把数据发过去。
	cmdID := "c-" + NewID()
	if err := m.sendCmdAsync(node, cmdID, CmdRequest{
		NodeID:     nodeID,
		Action:     ActionFilePush,
		Params:     map[string]any{"path": remotePath, "name": filepath.Base(remotePath), "transfer": key},
		IssuedBy:   "mock.operator",
		ApprovalID: "mock-approval",
	}); err != nil {
		return "", "", err
	}

	header := &TransferHeader{
		Transfer: key,
		Kind:     TransferKindFile,
		Path:     remotePath,
		Name:     filepath.Base(remotePath),
		Size:     int64(len(content)),
		SHA256:   hex.EncodeToString(sum[:]),
	}
	// 中心→终端方向的传输头必须签名，终端会验签
	if err := SignTransferHeader(nodeID, id, 0, header, m.priv); err != nil {
		return "", "", err
	}
	head, err := EncodeTransferFrame(TransferFrameHeader, 0, 0, id, header, nil)
	if err != nil {
		return "", "", err
	}
	if err := node.writeFrame(head, websocket.BinaryMessage); err != nil {
		return "", "", fmt.Errorf("发送传输头失败: %w", err)
	}
	seq := uint32(1)
	chunk := MaxTransferChunk
	for off := 0; off < len(content); off += chunk {
		end := off + chunk
		if end > len(content) {
			end = len(content)
		}
		flags := uint16(0)
		if end == len(content) {
			flags = TransferFlagLast
		}
		dataFrame, err := EncodeTransferFrame(TransferFrameData, flags, seq, id, nil, content[off:end])
		if err != nil {
			return "", "", err
		}
		if err := node.writeFrame(dataFrame, websocket.BinaryMessage); err != nil {
			return "", "", fmt.Errorf("发送数据块失败: %w", err)
		}
		seq++
	}
	endFrame, err := EncodeTransferFrame(TransferFrameEnd, 0, seq, id, nil, nil)
	if err != nil {
		return "", "", err
	}
	if err := node.writeFrame(endFrame, websocket.BinaryMessage); err != nil {
		return "", "", fmt.Errorf("发送结束帧失败: %w", err)
	}

	// 等终端回指令结果，确认落地成功
	res, err := m.waitCmdResult(ctx, cmdID)
	if err != nil {
		return "", "", err
	}
	if res.Status != ResultOK {
		return "", "", fmt.Errorf("终端拒绝推送: %s %s", res.Status, res.Error)
	}
	return remotePath, hex.EncodeToString(sum[:]), nil
}

// handleTransferFrame 处理来自终端的传输帧。
func (m *MockCenter) handleTransferFrame(node *mockNode, raw []byte) error {
	f, err := DecodeTransferFrame(raw)
	if err != nil {
		return err
	}
	switch f.Type {
	case TransferFrameHeader:
		return m.onTransferHeader(node, f)
	case TransferFrameData:
		return m.onTransferData(node, f)
	case TransferFrameEnd:
		return m.onTransferEnd(node, f)
	}
	return nil
}

// onTransferHeader 处理传输头：终端对拉取请求的回应，开始接收内容。
func (m *MockCenter) onTransferHeader(node *mockNode, f *TransferFrame) error {
	h := f.Header
	if h == nil {
		return errors.New("传输头为空")
	}
	key := TransferIDHex(f.ID)
	node.transferMu.Lock()
	_, isPull := node.pullWaiters[key]
	if isPull {
		if node.transfers == nil {
			node.transfers = map[string]*mockTransfer{}
		}
		node.transfers[key] = &mockTransfer{
			transfer: key,
			header:   h,
			sum:      sha256.New(),
			done:     make(chan struct{}),
		}
		node.transfersOrder = append(node.transfersOrder, key)
	}
	node.transferMu.Unlock()
	if !isPull {
		logkit.Info(fmt.Sprintf("mock 中心: 收到终端传输头 node=%s transfer=%s kind=%s", node.id, key, h.Kind))
	}
	return nil
}

// onTransferData 处理数据块。
func (m *MockCenter) onTransferData(node *mockNode, f *TransferFrame) error {
	key := TransferIDHex(f.ID)
	node.transferMu.Lock()
	sess, ok := node.transfers[key]
	if !ok {
		node.transferMu.Unlock()
		return fmt.Errorf("收到无对应会话的数据帧: %s", key)
	}
	_, _ = sess.buf.Write(f.Payload)
	_, _ = sess.sum.Write(f.Payload)
	sess.written += int64(len(f.Payload))
	node.transferMu.Unlock()
	return nil
}

// onTransferEnd 处理结束帧：把内容交给等待者。
func (m *MockCenter) onTransferEnd(node *mockNode, f *TransferFrame) error {
	key := TransferIDHex(f.ID)
	node.transferMu.Lock()
	sess, ok := node.transfers[key]
	if ok {
		delete(node.transfers, key)
		m.removeTransferOrder(node, key)
	}
	waiter, hasWaiter := node.pullWaiters[key]
	node.transferMu.Unlock()
	if !ok {
		return fmt.Errorf("收到无对应会话的结束帧: %s", key)
	}
	sum := hex.EncodeToString(sess.sum.Sum(nil))
	if sess.header != nil && sess.header.SHA256 != "" && !strings.EqualFold(sess.header.SHA256, sum) {
		err := fmt.Errorf("传输内容摘要不符: 期望 %s 实际 %s", sess.header.SHA256, sum)
		if hasWaiter {
			waiter.err = err
			close(waiter.done)
		}
		return err
	}
	if hasWaiter {
		waiter.content = sess.buf.Bytes()
		waiter.sum = sum
		waiter.name = sess.header.Name
		close(waiter.done)
	}
	return nil
}

// removeTransferOrder 从到达顺序里移除会话（调用方持 transferMu）。
func (m *MockCenter) removeTransferOrder(node *mockNode, key string) {
	for i, v := range node.transfersOrder {
		if v == key {
			node.transfersOrder = append(node.transfersOrder[:i], node.transfersOrder[i+1:]...)
			return
		}
	}
}

// verifyNodeTransferHeader 校验终端发来的传输头签名（mock 中心自测用）。
func (m *MockCenter) verifyNodeTransferHeader(nodeID string, id [TransferIDSize]byte, seq uint32, header *TransferHeader, pubs ...ed25519.PublicKey) bool {
	return VerifyTransferHeader(nodeID, id, seq, header, pubs...)
}
