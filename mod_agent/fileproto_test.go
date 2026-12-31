package mod_agent

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"testing"
)

func TestTransferFrameRoundTrip(t *testing.T) {
	id := newTransferID()
	header := &TransferHeader{
		Transfer: TransferIDHex(id),
		Kind:     TransferKindFile,
		Name:     "a.txt",
		Path:     "/tmp/a.txt",
		Size:     1234,
		SHA256:   "abc",
	}
	raw, err := EncodeTransferFrame(TransferFrameHeader, 0, 7, id, header, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !IsTransferFrame(raw) {
		t.Fatal("应识别为传输帧")
	}
	f, err := DecodeTransferFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Type != TransferFrameHeader || f.Seq != 7 {
		t.Fatalf("帧头解析异常: %+v", f)
	}
	if f.Header == nil || f.Header.Name != "a.txt" || f.Header.Size != 1234 {
		t.Fatalf("传输头解析异常: %+v", f.Header)
	}
	if TransferIDHex(f.ID) != TransferIDHex(id) {
		t.Fatalf("会话 ID 不一致: %s", TransferIDHex(f.ID))
	}
}

func TestTransferDataFrameRoundTrip(t *testing.T) {
	id := newTransferID()
	payload := bytes.Repeat([]byte("x"), 1024)
	raw, err := EncodeTransferFrame(TransferFrameData, TransferFlagLast, 1, id, nil, payload)
	if err != nil {
		t.Fatal(err)
	}
	f, err := DecodeTransferFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Flags&TransferFlagLast == 0 {
		t.Fatal("末帧标志丢失")
	}
	if !bytes.Equal(f.Payload, payload) {
		t.Fatalf("负载不一致: %d != %d", len(f.Payload), len(payload))
	}
}

func TestDecodeTransferFrameRejectsGarbage(t *testing.T) {
	if _, err := DecodeTransferFrame([]byte("not a frame")); err == nil {
		t.Fatal("非法帧应报错")
	}
	if _, err := DecodeTransferFrame([]byte{0x01, 0x02}); err == nil {
		t.Fatal("过短帧应报错")
	}
	// 长度字段超出实际数据
	raw := make([]byte, transferHeaderSize)
	raw[0], raw[1], raw[2], raw[3] = 0x4F, 0x46, 0x54, 0x31
	raw[4] = TransferVersion
	raw[5] = TransferFrameData
	raw[20+TransferIDSize-1] = 0xFF
	if _, err := DecodeTransferFrame(raw); err == nil {
		t.Fatal("长度超界的帧应报错")
	}
}

func TestTransferHeaderSignature(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	id := newTransferID()
	header := &TransferHeader{
		Transfer: TransferIDHex(id),
		Kind:     TransferKindFile,
		Path:     "/tmp/a.txt",
		Size:     10,
	}
	if err := SignTransferHeader("node-1", id, 0, header, priv); err != nil {
		t.Fatal(err)
	}
	if header.Sig == "" {
		t.Fatal("签名应写入传输头")
	}
	if !VerifyTransferHeader("node-1", id, 0, header, pub) {
		t.Fatal("签名应校验通过")
	}
	// 换一个节点 ID 应校验失败
	if VerifyTransferHeader("node-2", id, 0, header, pub) {
		t.Fatal("节点不匹配时不应通过")
	}
	// 篡改路径后应校验失败
	tampered := *header
	tampered.Path = "/etc/passwd"
	if VerifyTransferHeader("node-1", id, 0, &tampered, pub) {
		t.Fatal("内容被篡改时不应通过")
	}
	// 未知公钥应校验失败
	otherPub, _, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if VerifyTransferHeader("node-1", id, 0, header, otherPub) {
		t.Fatal("公钥不匹配时不应通过")
	}
}

func TestTransferHeaderSignatureSurvivesJSONRoundTrip(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	id := newTransferID()
	header := &TransferHeader{
		Transfer: TransferIDHex(id),
		Kind:     TransferKindFile,
		Path:     "/tmp/a.txt",
		Size:     10,
		SHA256:   "deadbeef",
	}
	if err := SignTransferHeader("node-1", id, 0, header, priv); err != nil {
		t.Fatal(err)
	}
	// 经 JSON 传输后仍应能验签
	raw, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	var got TransferHeader
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !VerifyTransferHeader("node-1", id, 0, &got, pub) {
		t.Fatal("JSON 往返后签名应仍能通过")
	}
}

func TestParseTransferID(t *testing.T) {
	id := newTransferID()
	hexID := TransferIDHex(id)
	parsed, err := ParseTransferID(hexID)
	if err != nil {
		t.Fatal(err)
	}
	if parsed != id {
		t.Fatal("解析出的会话 ID 应一致")
	}
	for _, bad := range []string{"", "zz", "abcd"} {
		if _, err := ParseTransferID(bad); err == nil {
			t.Errorf("非法会话 ID %q 应报错", bad)
		}
	}
}

func TestTransferManagerRejectsUnsignedPush(t *testing.T) {
	// 未配置中心公钥时，中心下发的传输头必须被拒绝
	tm := NewTransferManager("node-1", nil)
	id := newTransferID()
	header := &TransferHeader{Transfer: TransferIDHex(id), Kind: TransferKindFile, Path: "/tmp/x"}
	raw, err := EncodeTransferFrame(TransferFrameHeader, 0, 0, id, header, nil)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := tm.OnFrame(t.Context(), raw)
	if !ok {
		t.Fatal("应识别为传输帧")
	}
	if err == nil {
		t.Fatal("无公钥时未签名的传输头应被拒绝")
	}
}

func TestTransferManagerRejectsPushWithoutPending(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager("node-1", []ed25519.PublicKey{pub})
	id := newTransferID()
	header := &TransferHeader{Transfer: TransferIDHex(id), Kind: TransferKindFile, Path: "/tmp/x", Size: 3}
	if err := SignTransferHeader("node-1", id, 0, header, priv); err != nil {
		t.Fatal(err)
	}
	raw, err := EncodeTransferFrame(TransferFrameHeader, 0, 0, id, header, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.OnFrame(t.Context(), raw); err == nil {
		t.Fatal("没有等待会话时中心推送应被拒绝")
	}
}
