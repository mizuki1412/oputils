package mod_agent

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// 文件传输帧：wss 通道上除文本 JSON 消息外的第二种帧格式，用于文件与目录的流式收发。
//
// 一帧结构（大端）：
//
//	偏移  长度  说明
//	0     4     magic "OFT1"
//	4     1     版本
//	5     1     帧类型
//	6     2     标志位
//	8     4     序号 seq
//	12    16    传输会话 ID（原始字节）
//	28    8     负载长度
//	36    N     负载
//
// 头帧的负载是 JSON 描述；数据帧的负载是文件字节；结束帧无负载。
const (
	// TransferMagic 帧魔数："OFT1"。
	TransferMagic uint32 = 0x4F465431
	// TransferVersion 传输帧版本。
	TransferVersion uint8 = 1
	// TransferIDSize 传输会话 ID 字节数。
	TransferIDSize = 16
)

// 传输帧类型。
const (
	// TransferFrameHeader 结构化头帧（JSON 描述）。
	TransferFrameHeader uint8 = 1
	// TransferFrameData 数据帧（文件字节）。
	TransferFrameData uint8 = 2
	// TransferFrameEnd 结束帧。
	TransferFrameEnd uint8 = 3
)

// 传输帧标志位。
const (
	// TransferFlagLast 最后一个数据帧。
	TransferFlagLast uint16 = 1 << 0
)

// transferHeaderSize 帧固定头长度：magic(4)+version(1)+type(1)+flags(2)+seq(4)+id(16)+len(8)。
const transferHeaderSize = 4 + 1 + 1 + 2 + 4 + TransferIDSize + 8

// MaxTransferChunk 单个数据帧最大负载字节数；与 MaxFrameBytes 对齐，避免超大帧撑爆内存。
const MaxTransferChunk = MaxFrameBytes - transferHeaderSize

var (
	// ErrBadTransferFrame 传输帧格式错误。
	ErrBadTransferFrame = errors.New("传输帧格式错误")
	// ErrTransferChunkTooLarge 数据帧负载超过上限。
	ErrTransferChunkTooLarge = errors.New("传输数据块超过上限")
	// ErrTransferSignature 传输头签名校验失败。
	ErrTransferSignature = errors.New("传输头签名校验失败")
)

// TransferHeader 传输头帧的 JSON 描述。
type TransferHeader struct {
	// Transfer 传输会话 ID（十六进制字符串）。
	Transfer string `json:"transfer"`
	// Kind 传输类型：file（单文件）、dir（目录打包）。
	Kind string `json:"kind"`
	// Name 文件名。
	Name string `json:"name,omitempty"`
	// Path 源路径（终端→中心）或落地路径（中心→终端）。
	Path string `json:"path,omitempty"`
	// Size 文件总字节数。
	Size int64 `json:"size"`
	// SHA256 完整内容摘要，传输结束后校验。
	SHA256 string `json:"sha256,omitempty"`
	// Mode 文件权限位。
	Mode uint32 `json:"mode,omitempty"`
	// Sig 中心签名（中心→终端方向必填）；终端→中心方向留空。
	Sig string `json:"sig,omitempty"`
	// Error 失败原因。
	Error string `json:"error,omitempty"`
}

// FileEntry 目录清单条目。
type FileEntry struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Mode     uint32 `json:"mode"`
	Modified int64  `json:"modified"`
	IsDir    bool   `json:"is_dir"`
}

// TransferFrame 是解析后的传输帧。
type TransferFrame struct {
	Type    uint8
	Flags   uint16
	Seq     uint32
	ID      [TransferIDSize]byte
	Header  *TransferHeader
	Payload []byte
}

// TransferIDHex 把传输会话 ID 编码成十六进制字符串。
func TransferIDHex(id [TransferIDSize]byte) string {
	return fmt.Sprintf("%x", id[:])
}

// ParseTransferID 解析十六进制传输会话 ID。
func ParseTransferID(s string) ([TransferIDSize]byte, error) {
	var id [TransferIDSize]byte
	b, err := hex.DecodeString(s)
	if err != nil {
		return id, fmt.Errorf("传输会话 ID 非法: %w", err)
	}
	if len(b) != TransferIDSize {
		return id, fmt.Errorf("传输会话 ID 长度无效: %d", len(b))
	}
	copy(id[:], b)
	return id, nil
}

// EncodeTransferFrame 编码一个传输帧。
func EncodeTransferFrame(typ uint8, flags uint16, seq uint32, id [TransferIDSize]byte, header *TransferHeader, data []byte) ([]byte, error) {
	var head []byte
	if header != nil {
		b, err := json.Marshal(header)
		if err != nil {
			return nil, fmt.Errorf("序列化传输头失败: %w", err)
		}
		head = b
	}
	total := len(head) + len(data)
	out := make([]byte, transferHeaderSize+total)
	binary.BigEndian.PutUint32(out[0:4], TransferMagic)
	out[4] = TransferVersion
	out[5] = typ
	binary.BigEndian.PutUint16(out[6:8], flags)
	binary.BigEndian.PutUint32(out[8:12], seq)
	copy(out[12:12+TransferIDSize], id[:])
	binary.BigEndian.PutUint64(out[12+TransferIDSize:20+TransferIDSize], uint64(total))
	copy(out[transferHeaderSize:], head)
	copy(out[transferHeaderSize+len(head):], data)
	return out, nil
}

// DecodeTransferFrame 解析传输帧；不是传输帧时返回 ErrBadTransferFrame。
func DecodeTransferFrame(raw []byte) (*TransferFrame, error) {
	if len(raw) < transferHeaderSize {
		return nil, ErrBadTransferFrame
	}
	if binary.BigEndian.Uint32(raw[0:4]) != TransferMagic {
		return nil, ErrBadTransferFrame
	}
	if raw[4] != TransferVersion {
		return nil, fmt.Errorf("%w: 不支持的传输帧版本 %d", ErrBadTransferFrame, raw[4])
	}
	total := binary.BigEndian.Uint64(raw[12+TransferIDSize : 20+TransferIDSize])
	if total > uint64(len(raw)-transferHeaderSize) {
		return nil, fmt.Errorf("%w: 长度字段超出实际数据", ErrBadTransferFrame)
	}
	body := raw[transferHeaderSize : transferHeaderSize+int(total)]
	f := &TransferFrame{
		Type:  raw[5],
		Flags: binary.BigEndian.Uint16(raw[6:8]),
		Seq:   binary.BigEndian.Uint32(raw[8:12]),
	}
	copy(f.ID[:], raw[12:12+TransferIDSize])
	switch f.Type {
	case TransferFrameHeader:
		var h TransferHeader
		if err := json.Unmarshal(body, &h); err != nil {
			return nil, fmt.Errorf("%w: 传输头解析失败: %v", ErrBadTransferFrame, err)
		}
		f.Header = &h
	case TransferFrameData:
		if len(body) > MaxTransferChunk {
			return nil, ErrTransferChunkTooLarge
		}
		f.Payload = body
	case TransferFrameEnd:
		// 结束帧不带负载
	default:
		return nil, fmt.Errorf("%w: 未知传输帧类型 %d", ErrBadTransferFrame, f.Type)
	}
	return f, nil
}

// IsTransferFrame 判断原始帧是否是传输帧（用于区分文本 JSON 消息）。
func IsTransferFrame(raw []byte) bool {
	return len(raw) >= 4 && binary.BigEndian.Uint32(raw[0:4]) == TransferMagic
}

// TransferSigningInput 传输头帧的签名原文：前缀 + 节点 + 会话 ID + 序号 + 传输头原始字节。
// 传输头的 Sig 字段本身不参与签名（omitempty 空值即不出现，保证字节一致）。
func TransferSigningInput(nodeID string, id [TransferIDSize]byte, seq uint32, headerRaw []byte) []byte {
	buf := make([]byte, 0, len(SignPrefix)+len(nodeID)+TransferIDSize*2+len(headerRaw)+32)
	buf = append(buf, SignPrefix...)
	buf = append(buf, '\n')
	buf = append(buf, "transfer"...)
	buf = append(buf, '\n')
	buf = append(buf, nodeID...)
	buf = append(buf, '\n')
	buf = append(buf, TransferIDHex(id)...)
	buf = append(buf, '\n')
	buf = binary.BigEndian.AppendUint32(buf, seq)
	buf = append(buf, '\n')
	buf = append(buf, headerRaw...)
	return buf
}

// SignTransferHeader 用中心私钥给传输头签名，并把签名写回头部。
func SignTransferHeader(nodeID string, id [TransferIDSize]byte, seq uint32, header *TransferHeader, priv ed25519.PrivateKey) error {
	if header == nil {
		return errors.New("传输头为空")
	}
	if len(priv) != ed25519.PrivateKeySize {
		return errors.New("签名私钥无效")
	}
	header.Sig = ""
	raw, err := json.Marshal(header)
	if err != nil {
		return fmt.Errorf("序列化传输头失败: %w", err)
	}
	sig := ed25519.Sign(priv, TransferSigningInput(nodeID, id, seq, raw))
	header.Sig = base64.StdEncoding.EncodeToString(sig)
	return nil
}

// VerifyTransferHeader 校验传输头签名，支持多把公钥轮换。
// 校验对象是去掉 Sig 字段后重新序列化的字节，必须与签名时的字节一致。
func VerifyTransferHeader(nodeID string, id [TransferIDSize]byte, seq uint32, header *TransferHeader, pubs ...ed25519.PublicKey) bool {
	if header == nil || header.Sig == "" {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(header.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	header.Sig = ""
	raw, err := json.Marshal(header)
	if err != nil {
		return false
	}
	input := TransferSigningInput(nodeID, id, seq, raw)
	for _, pub := range pubs {
		if len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, input, sig) {
			return true
		}
	}
	return false
}
