package mod_agent

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func newTestKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	return pub, priv
}

func keysOf(pub ed25519.PublicKey) []ed25519.PublicKey {
	return []ed25519.PublicKey{pub}
}

func TestSignedEnvelopeVerify(t *testing.T) {
	pub, priv := newTestKeyPair(t)
	payload := CmdPayload{
		CmdID: "c-1", Action: "status.get", Params: json.RawMessage(`{}`), IssuedBy: "ops.alice",
	}
	env, err := NewSignedEnvelope(TypeCmd, "node-1", payload, 30*time.Second, priv)
	if err != nil {
		t.Fatalf("签名构造失败: %v", err)
	}
	nonces := NewNonceCache()
	policy := VerifyPolicy{NodeID: "node-1", PublicKeys: keysOf(pub), Nonces: nonces}
	if err := VerifySignedEnvelope(env, policy); err != nil {
		t.Fatalf("验签失败: %v", err)
	}
	if err := VerifySignedEnvelope(env, policy); !errors.Is(err, ErrReplay) {
		t.Fatalf("重复消息应判定重放，得到 %v", err)
	}

	// 篡改参数后签名应失败（换新 nonce 缓存避免先命中重放）
	tampered := *env
	tampered.Payload = json.RawMessage(`{"cmd_id":"c-1","action":"service.restart","params":{"service":"nginx.service"},"issued_by":"ops.alice"}`)
	policy2 := VerifyPolicy{NodeID: "node-1", PublicKeys: keysOf(pub), Nonces: NewNonceCache()}
	if err := VerifySignedEnvelope(&tampered, policy2); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("篡改负载应验签失败，得到 %v", err)
	}

	// 节点不匹配
	policy3 := VerifyPolicy{NodeID: "node-2", PublicKeys: keysOf(pub), Nonces: NewNonceCache()}
	if err := VerifySignedEnvelope(env, policy3); !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("节点不匹配应被拒绝，得到 %v", err)
	}

	// 过期（时间在 skew 范围内但超过 expires_at）
	policy4 := VerifyPolicy{
		Now: time.Unix(env.ExpiresAt+1, 0), NodeID: "node-1",
		PublicKeys: keysOf(pub), Nonces: NewNonceCache(),
	}
	if err := VerifySignedEnvelope(env, policy4); !errors.Is(err, ErrExpired) {
		t.Fatalf("过期消息应被拒绝，得到 %v", err)
	}

	// 时间偏差过大
	policy5 := VerifyPolicy{
		Now: time.Unix(env.TS+int64(MaxClockSkew/time.Second)+10, 0), NodeID: "node-1",
		PublicKeys: keysOf(pub), Nonces: NewNonceCache(),
	}
	if err := VerifySignedEnvelope(env, policy5); !errors.Is(err, ErrClockSkew) {
		t.Fatalf("时间偏差过大应被拒绝，得到 %v", err)
	}
}

func TestSignedEnvelopeRejectsLongTTL(t *testing.T) {
	pub, priv := newTestKeyPair(t)
	env := &Envelope{
		V: ProtocolVersion, Type: TypeCmd, MsgID: "m-1", NodeID: "node-1",
		TS: 1000, ExpiresAt: 1000 + int64(MaxCmdTTL/time.Second) + 1,
		Nonce: "n-1", Payload: json.RawMessage(`{}`),
	}
	if err := SignEnvelope(env, priv); err != nil {
		t.Fatal(err)
	}
	err := VerifySignedEnvelope(env, VerifyPolicy{
		Now: time.Unix(1000, 0), NodeID: "node-1", PublicKeys: keysOf(pub),
	})
	if !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("超长有效期应被拒绝，得到 %v", err)
	}
}

func TestSignedEnvelopeRejectsUnknownType(t *testing.T) {
	pub, priv := newTestKeyPair(t)
	env, err := NewSignedEnvelope(TypeWelcome, "node-1", map[string]any{"x": 1}, 30*time.Second, priv)
	if err != nil {
		t.Fatal(err)
	}
	err = VerifySignedEnvelope(env, VerifyPolicy{
		NodeID: "node-1", PublicKeys: keysOf(pub), Nonces: NewNonceCache(),
	})
	if !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("非下发类型应被拒绝，得到 %v", err)
	}
}

func TestKeyPEMRoundTrip(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	privPEM, err := EncodePrivateKeyPEM(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, err := EncodePublicKeyPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	gotPriv, err := ParsePrivateKey(privPEM)
	if err != nil || !gotPriv.Equal(priv) {
		t.Fatalf("私钥 PEM 解析不一致: %v", err)
	}
	gotPub, err := ParsePublicKey(pubPEM)
	if err != nil || !gotPub.Equal(pub) {
		t.Fatalf("公钥 PEM 解析不一致: %v", err)
	}
	seedB64 := base64.StdEncoding.EncodeToString(priv.Seed())
	seedPriv, err := ParsePrivateKey([]byte(seedB64))
	if err != nil || !seedPriv.Equal(priv) {
		t.Fatalf("种子 base64 解析不一致: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	gotPub2, err := ParsePublicKey([]byte(pubB64))
	if err != nil || !gotPub2.Equal(pub) {
		t.Fatalf("公钥 base64 解析不一致: %v", err)
	}
}
