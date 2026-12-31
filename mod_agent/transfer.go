package mod_agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// TransferManager 管理文件传输会话：终端既是被拉取方（发送本地文件），也是接收方（接收中心推送的文件）。
// 所有内容走同一条 wss 连接上的二进制帧；中心→终端方向的传输头带 Ed25519 签名。
type TransferManager struct {
	mu sync.Mutex

	nodeID string
	// pubKeys 中心公钥集合，用于校验中心下发的传输头。
	pubKeys []ed25519.PublicKey
	// write 帧写出口；为 nil 表示未接入通道。
	write func(frame []byte) error

	// recv 正在接收的传输会话：会话 ID -> 接收状态。
	recv map[string]*recvSession
	// recvOrder 接收会话的到达顺序，用于把数据帧归到正确的会话。
	recvOrder []string
	// pending 等待中心推送落地的会话：会话 ID -> 等待结构。
	pending map[string]*transferWaiter
}

// transferWaiter 等待中心推送完成。
type transferWaiter struct {
	done chan struct{}
	err  error
	// target 指令中已通过本地白名单校验的落地路径。
	target string
	// path 落地文件路径。
	path string
	// size 落地文件字节数。
	size int64
	// sum 落地文件摘要。
	sum string
}

// recvSession 接收中的传输会话。
type recvSession struct {
	transfer string
	// target 落地文件路径。
	target string
	// file 落地文件句柄。
	file *os.File
	// sum 内容摘要计算器。
	sum hash.Hash
	// written 已写入字节数。
	written int64
	// declared 中心声明的总大小；-1 表示未知。
	declared int64
	// wantSum 中心声明的摘要，用于校验。
	wantSum string
}

// NewTransferManager 创建传输管理器。
func NewTransferManager(nodeID string, pubKeys []ed25519.PublicKey) *TransferManager {
	return &TransferManager{
		nodeID:    nodeID,
		pubKeys:   pubKeys,
		recv:      map[string]*recvSession{},
		pending:   map[string]*transferWaiter{},
		write:     nil,
		recvOrder: nil,
	}
}

// SetWriter 注入帧写出口。
func (t *TransferManager) SetWriter(fn func(frame []byte) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.write = fn
}

// Writer 返回当前帧写出口。
func (t *TransferManager) Writer() func([]byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.write
}

// SendFile 把本地文件流式发送给中心；transferID 为空时自动生成。
func (t *TransferManager) SendFile(ctx context.Context, path string, transferID string) (*FilePullResult, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}
	sum, err := hashFile(path)
	if err != nil {
		return nil, fmt.Errorf("计算摘要失败: %w", err)
	}
	return t.sendStream(ctx, path, TransferKindFile, filepath.Base(path), st.Size(), sum, transferID)
}

// PackDir 把目录打成 tar.gz 后发送给中心；transferID 为空时自动生成。
func (t *TransferManager) PackDir(ctx context.Context, dir string, transferID string) (*FilePullResult, error) {
	archive, sum, err := archiveDirTo(dir)
	if err != nil {
		return nil, err
	}
	defer os.Remove(archive)
	st, err := os.Stat(archive)
	if err != nil {
		return nil, fmt.Errorf("读取归档失败: %w", err)
	}
	return t.sendStream(ctx, archive, TransferKindDir, filepath.Base(dir)+".tar.gz", st.Size(), sum, transferID)
}

// sendStream 通用发送流程：头帧 → 数据帧 → 结束帧。
func (t *TransferManager) sendStream(ctx context.Context, path, kind, name string, size int64, sum string, transferID string) (*FilePullResult, error) {
	write := t.Writer()
	if write == nil {
		return nil, errors.New("当前进程未注册文件传输通道")
	}
	id, err := resolveTransferID(transferID)
	if err != nil {
		return nil, err
	}
	header := &TransferHeader{
		Transfer: TransferIDHex(id),
		Kind:     kind,
		Name:     name,
		Path:     path,
		Size:     size,
		SHA256:   sum,
	}
	frame, err := EncodeTransferFrame(TransferFrameHeader, 0, 0, id, header, nil)
	if err != nil {
		return nil, err
	}
	if err := write(frame); err != nil {
		return nil, fmt.Errorf("发送传输头失败: %w", err)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开文件失败: %w", err)
	}
	defer f.Close()

	seq := uint32(1)
	buf := make([]byte, MaxTransferChunk)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := io.ReadFull(f, buf)
		if n > 0 {
			flags := uint16(0)
			if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
				flags = TransferFlagLast
			}
			dataFrame, err := EncodeTransferFrame(TransferFrameData, flags, seq, id, nil, buf[:n])
			if err != nil {
				return nil, err
			}
			if err := write(dataFrame); err != nil {
				return nil, fmt.Errorf("发送数据块失败: %w", err)
			}
			seq++
		}
		if readErr != nil {
			if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
				break
			}
			return nil, fmt.Errorf("读取文件失败: %w", readErr)
		}
	}
	endFrame, err := EncodeTransferFrame(TransferFrameEnd, 0, seq, id, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := write(endFrame); err != nil {
		return nil, fmt.Errorf("发送结束帧失败: %w", err)
	}
	return &FilePullResult{
		Transfer: TransferIDHex(id),
		Kind:     kind,
		Path:     path,
		Name:     name,
		Size:     size,
		SHA256:   sum,
	}, nil
}

// ReceiveFile 等待中心推送文件落地到目标路径。
// 中心通过 file.push 指令带上 transfer 与落地路径，终端在此等待数据帧到达。
// 会话通常已在指令校验阶段用 RegisterPush 预登记，这里复用同一个等待者。
func (t *TransferManager) ReceiveFile(ctx context.Context, p FilePushParams) (*FilePushResult, error) {
	id, err := resolveTransferID(p.Transfer)
	if err != nil {
		return nil, err
	}
	key := TransferIDHex(id)
	t.mu.Lock()
	waiter, ok := t.pending[key]
	if !ok {
		waiter = &transferWaiter{done: make(chan struct{})}
		t.pending[key] = waiter
	}
	if waiter.target == "" {
		waiter.target = p.Path
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, key)
		t.mu.Unlock()
	}()

	select {
	case <-waiter.done:
		if waiter.err != nil {
			return nil, waiter.err
		}
		return &FilePushResult{Path: waiter.path, Size: waiter.size, SHA256: waiter.sum}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RegisterPush 预登记一个待接收的推送会话。
// 中心下发 file.push 指令后会立刻开始发传输帧，因此必须在指令校验通过的当下就登记，
// 不能等到动作真正执行（动作是异步派发的，会晚于传输帧到达）。
func (t *TransferManager) RegisterPush(transferID, target string) error {
	id, err := resolveTransferID(transferID)
	if err != nil {
		return err
	}
	key := TransferIDHex(id)
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.pending[key]; exists {
		return errors.New("该传输会话已在等待中")
	}
	t.pending[key] = &transferWaiter{done: make(chan struct{}), target: target}
	return nil
}

// UnregisterPush 取消一个预登记的推送会话（动作未执行时清理）。
func (t *TransferManager) UnregisterPush(transferID string) {
	id, err := resolveTransferID(transferID)
	if err != nil {
		return
	}
	t.mu.Lock()
	delete(t.pending, TransferIDHex(id))
	t.mu.Unlock()
}

// OnFrame 处理收到的传输帧；返回 true 表示该帧是传输帧。
func (t *TransferManager) OnFrame(ctx context.Context, raw []byte) (bool, error) {
	f, err := DecodeTransferFrame(raw)
	if err != nil {
		return false, err
	}
	switch f.Type {
	case TransferFrameHeader:
		return true, t.onHeader(ctx, f)
	case TransferFrameData:
		return true, t.onData(f)
	case TransferFrameEnd:
		return true, t.onEnd(f)
	}
	return true, nil
}

// onHeader 处理传输头。中心→终端方向必须验签；验签失败直接拒绝，不创建接收会话。
func (t *TransferManager) onHeader(ctx context.Context, f *TransferFrame) error {
	h := f.Header
	if h == nil {
		return errors.New("传输头为空")
	}
	if h.Transfer != TransferIDHex(f.ID) {
		return fmt.Errorf("传输头会话 ID 与帧不一致: %q", h.Transfer)
	}
	if !VerifyTransferHeader(t.nodeID, f.ID, f.Seq, h, t.pubKeys...) {
		return ErrTransferSignature
	}
	t.mu.Lock()
	if _, ok := t.recv[h.Transfer]; ok {
		t.mu.Unlock()
		return nil
	}
	waiter, hasWaiter := t.pending[h.Transfer]
	t.mu.Unlock()

	if !hasWaiter {
		// 中心主动推送但终端没在等：拒绝，避免被中心塞入任意文件
		return fmt.Errorf("没有等待中的传输会话: %s", h.Transfer)
	}

	// 落地路径以指令里已通过本地白名单校验的路径为准，传输头只能提供文件名
	target := waiter.target
	if target == "" {
		target = h.Path
	}
	if h.Name != "" {
		target = filepath.Join(filepath.Dir(target), h.Name)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("创建落地目录失败: %w", err)
	}
	fd, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("创建落地文件失败 %s: %w", target, err)
	}
	t.mu.Lock()
	t.recv[h.Transfer] = &recvSession{
		transfer: h.Transfer,
		target:   target,
		file:     fd,
		sum:      sha256.New(),
		declared: h.Size,
		wantSum:  h.SHA256,
	}
	t.recvOrder = append(t.recvOrder, h.Transfer)
	t.mu.Unlock()
	return nil
}

// onData 处理数据帧：按会话 ID 归入对应接收会话。
func (t *TransferManager) onData(f *TransferFrame) error {
	id := TransferIDHex(f.ID)
	t.mu.Lock()
	sess, ok := t.recv[id]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("收到无对应会话的数据帧: %s", id)
	}
	t.mu.Lock()
	if _, err := sess.file.Write(f.Payload); err != nil {
		t.mu.Unlock()
		return fmt.Errorf("写入落地文件失败: %w", err)
	}
	sess.written += int64(len(f.Payload))
	_, _ = sess.sum.Write(f.Payload)
	t.mu.Unlock()
	return nil
}

// onEnd 处理结束帧：关闭文件、校验大小与摘要，并把结果交给等待者。
func (t *TransferManager) onEnd(f *TransferFrame) error {
	id := TransferIDHex(f.ID)
	t.mu.Lock()
	sess, ok := t.recv[id]
	if ok {
		delete(t.recv, id)
		t.removeOrderLocked(id)
	}
	waiter, hasWaiter := t.pending[id]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("收到无对应会话的结束帧: %s", id)
	}
	if err := sess.file.Close(); err != nil {
		return fmt.Errorf("关闭落地文件失败: %w", err)
	}
	sum := hex.EncodeToString(sess.sum.Sum(nil))
	// 校验不通过也要唤醒等待者，否则 file.push 会一直阻塞到超时
	verifyErr := error(nil)
	if sess.declared >= 0 && sess.declared != sess.written {
		verifyErr = fmt.Errorf("落地文件大小不符: 期望 %d 实际 %d", sess.declared, sess.written)
	} else if sess.wantSum != "" && !equalFoldHex(sess.wantSum, sum) {
		verifyErr = fmt.Errorf("落地文件摘要不符: 期望 %s 实际 %s", sess.wantSum, sum)
	}
	if verifyErr != nil {
		if hasWaiter {
			waiter.err = verifyErr
			close(waiter.done)
		}
		return verifyErr
	}
	if !hasWaiter {
		return nil
	}
	waiter.path = sess.target
	waiter.size = sess.written
	waiter.sum = sum
	close(waiter.done)
	return nil
}

// removeOrderLocked 从到达顺序里移除会话（调用方持锁）。
func (t *TransferManager) removeOrderLocked(id string) {
	for i, v := range t.recvOrder {
		if v == id {
			t.recvOrder = append(t.recvOrder[:i], t.recvOrder[i+1:]...)
			return
		}
	}
}

// PendingCount 当前等待中的推送会话数。
func (t *TransferManager) PendingCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending)
}

// equalFoldHex 比较两个十六进制摘要（大小写不敏感）。
func equalFoldHex(a, b string) bool {
	return len(a) == len(b) && hexEqualFold(a, b)
}

func hexEqualFold(a, b string) bool {
	lower := func(s string) string {
		out := []byte(s)
		for i := range out {
			if out[i] >= 'A' && out[i] <= 'F' {
				out[i] += 'a' - 'A'
			}
		}
		return string(out)
	}
	return lower(a) == lower(b)
}

// newTransferID 生成传输会话 ID。
func newTransferID() [TransferIDSize]byte {
	var id [TransferIDSize]byte
	if _, err := io.ReadFull(rand.Reader, id[:]); err != nil {
		// 随机源不可用时退化为随机串派生，保证 ID 唯一性够用
		n := NewID()
		copy(id[:], []byte(n)[:TransferIDSize])
	}
	return id
}

// resolveTransferID 解析传输会话 ID；为空时生成新的。
func resolveTransferID(s string) ([TransferIDSize]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return newTransferID(), nil
	}
	return ParseTransferID(s)
}
