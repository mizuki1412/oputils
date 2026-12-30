package mod_agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

// GenerateKeyPair 生成 Ed25519 密钥对。
func GenerateKeyPair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("生成 Ed25519 密钥失败: %w", err)
	}
	return pub, priv, nil
}

// EncodePrivateKeyPEM 将私钥编码为 PKCS#8 PEM。
func EncodePrivateKeyPEM(priv ed25519.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// EncodePublicKeyPEM 将公钥编码为 PKIX PEM。
func EncodePublicKeyPEM(pub ed25519.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// ParsePrivateKey 解析 Ed25519 私钥：支持 PKCS#8 PEM，以及 base64/hex 编码的 64 字节私钥或 32 字节种子。
func ParsePrivateKey(data []byte) (ed25519.PrivateKey, error) {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 {
		return nil, errors.New("私钥内容为空")
	}
	if strings.Contains(string(data), "-----BEGIN") {
		block, _ := pem.Decode(data)
		if block == nil {
			return nil, errors.New("私钥 PEM 解析失败")
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("解析 PKCS#8 私钥失败: %w", err)
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("私钥不是 Ed25519 类型")
		}
		return priv, nil
	}
	raw, err := decodeKeyBytes(data)
	if err != nil {
		return nil, err
	}
	switch len(raw) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	default:
		return nil, fmt.Errorf("私钥长度无效: %d", len(raw))
	}
}

// ParsePublicKey 解析 Ed25519 公钥：支持 PKIX PEM，以及 base64/hex 编码的 32 字节公钥。
func ParsePublicKey(data []byte) (ed25519.PublicKey, error) {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 {
		return nil, errors.New("公钥内容为空")
	}
	if strings.Contains(string(data), "-----BEGIN") {
		block, _ := pem.Decode(data)
		if block == nil {
			return nil, errors.New("公钥 PEM 解析失败")
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("解析公钥失败: %w", err)
		}
		pub, ok := key.(ed25519.PublicKey)
		if !ok {
			return nil, errors.New("公钥不是 Ed25519 类型")
		}
		return pub, nil
	}
	raw, err := decodeKeyBytes(data)
	if err != nil {
		return nil, err
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("公钥长度无效: %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func decodeKeyBytes(data []byte) ([]byte, error) {
	if raw, err := base64.StdEncoding.DecodeString(string(data)); err == nil {
		return raw, nil
	}
	if raw, err := hex.DecodeString(string(data)); err == nil {
		return raw, nil
	}
	return nil, errors.New("密钥既不是合法 PEM，也不是 base64/hex 编码")
}

// LoadPrivateKey 读取 Ed25519 私钥文件。
func LoadPrivateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取私钥文件 %s 失败: %w", path, err)
	}
	priv, err := ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("解析私钥文件 %s 失败: %w", path, err)
	}
	return priv, nil
}

// LoadPublicKey 读取 Ed25519 公钥文件。
func LoadPublicKey(path string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取公钥文件 %s 失败: %w", path, err)
	}
	pub, err := ParsePublicKey(data)
	if err != nil {
		return nil, fmt.Errorf("解析公钥文件 %s 失败: %w", path, err)
	}
	return pub, nil
}

// LoadPublicKeys 读取多把中心公钥，支持密钥轮换。
func LoadPublicKeys(paths []string) ([]ed25519.PublicKey, error) {
	if len(paths) == 0 {
		return nil, errors.New("未配置中心公钥 public_keys")
	}
	keys := make([]ed25519.PublicKey, 0, len(paths))
	for _, p := range paths {
		key, err := LoadPublicKey(strings.TrimSpace(p))
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// ensureCenterKeyFiles 加载或生成 mock 中心密钥对，返回私钥与公钥文件路径。
func ensureCenterKeyFiles(keyPath string) (ed25519.PrivateKey, string, error) {
	if strings.TrimSpace(keyPath) == "" {
		keyPath = "mock-center-key.pem"
	}
	pubPath := keyPath + ".pub"
	_, statErr := os.Stat(keyPath)
	if errors.Is(statErr, os.ErrNotExist) {
		pub, priv, err := GenerateKeyPair()
		if err != nil {
			return nil, "", err
		}
		privPEM, err := EncodePrivateKeyPEM(priv)
		if err != nil {
			return nil, "", err
		}
		pubPEM, err := EncodePublicKeyPEM(pub)
		if err != nil {
			return nil, "", err
		}
		if err := os.WriteFile(keyPath, privPEM, 0o600); err != nil {
			return nil, "", fmt.Errorf("写入私钥失败: %w", err)
		}
		if err := os.WriteFile(pubPath, pubPEM, 0o644); err != nil {
			return nil, "", fmt.Errorf("写入公钥失败: %w", err)
		}
		return priv, pubPath, nil
	}
	if statErr != nil {
		return nil, "", fmt.Errorf("读取密钥文件失败: %w", statErr)
	}
	priv, err := LoadPrivateKey(keyPath)
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(pubPath); errors.Is(err, os.ErrNotExist) {
		pubPEM, err := EncodePublicKeyPEM(priv.Public().(ed25519.PublicKey))
		if err != nil {
			return nil, "", err
		}
		if err := os.WriteFile(pubPath, pubPEM, 0o644); err != nil {
			return nil, "", fmt.Errorf("写入公钥失败: %w", err)
		}
	}
	return priv, pubPath, nil
}
