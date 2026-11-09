package store

// API 凭证的静态加密。
//
// 威胁模型：settings.json 常被复制、备份、贴进聊天窗口或误提交到 Git。
// 这里保证「只有 settings.json 泄露」时看不到 API Key/Secret/Passphrase：
//   - 明文只存在于进程内存（Settings.APIKey 等字段 json:"-"）；
//   - 落盘的是 v1.<keyId>.<base64(nonce||AES-256-GCM 密文)>；
//   - 密钥是 32 字节随机数，默认在数据目录 credentials.key（0600），
//     也可用环境变量 COINOPTION_MASTER_KEY 提供（优先级更高）。
//
// 边界：如果攻击者同时拿到 settings.json 和 credentials.key（例如整个
// ~/.coinoption 目录被打包），加密不能提供额外保护；这种情况请依赖
// 全盘加密（FileVault）与目录 0700。把 COINOPTION_MASTER_KEY 放进
// 系统钥匙串/密码管理器再注入环境变量，可以做到密钥与密文分离。
//
// 密钥丢失时不会静默清空密文：LoadSettings 把原因写进 CredsError，
// SaveSettings 在 CredsError 非空时保留原密文，等用户重新填写或显式清除。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	// CredentialsKeyEnv 可替代 credentials.key 提供主密钥（base64 或 hex，
	// 32 字节）。环境变量优先于密钥文件，便于把密钥放进系统钥匙串。
	CredentialsKeyEnv = "COINOPTION_MASTER_KEY"

	credentialsKeyFile = "credentials.key"
	credentialsKeyTag  = "coinoption-key-v1:"
	credentialsEnvTag  = "v1"
	credentialsAADTag  = "coinoption/api-credentials/v1|"
)

// ErrCredentialsKeyMissing 密钥文件不存在且未设置环境变量。
var ErrCredentialsKeyMissing = errors.New(
	"未找到凭证加密密钥：请恢复 credentials.key，或设置环境变量 " + CredentialsKeyEnv)

// credentialPayload 解密后的明文结构。字段名故意用单字母，即使密文被
// 错误地当明文打印也不会泄露字段语义。
type credentialPayload struct {
	Key        string `json:"k"`
	Secret     string `json:"s"`
	Passphrase string `json:"p"`
}

// sealCredentials 把三项凭证加密为字符串信封。
func sealCredentials(master []byte, key, secret, passphrase string) (string, error) {
	if len(master) != 32 {
		return "", errors.New("master key 必须是 32 字节")
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return "", fmt.Errorf("初始化 AES: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("初始化 GCM: %w", err)
	}
	kid := credentialsKeyID(master)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("生成 nonce: %w", err)
	}
	plain, err := json.Marshal(credentialPayload{Key: key, Secret: secret, Passphrase: passphrase})
	if err != nil {
		return "", fmt.Errorf("序列化凭证: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, plain, credentialsAAD(kid))
	buf := append(nonce, sealed...)
	return credentialsEnvTag + "." + kid + "." + base64.RawURLEncoding.EncodeToString(buf), nil
}

// openCredentials 解密信封。每次读取都重新解析密钥，便于运行期切换
// COINOPTION_MASTER_KEY（测试/多环境）而不需要重建 Store。
func (s *Store) openCredentials(envelope string) (string, string, string, error) {
	parts := strings.Split(strings.TrimSpace(envelope), ".")
	if len(parts) != 3 || parts[0] != credentialsEnvTag {
		return "", "", "", errors.New("密文格式无法识别（期待 v1.<keyId>.<base64>）")
	}
	kid := parts[1]
	master, err := s.loadCredentialsKey()
	if err != nil {
		return "", "", "", err
	}
	if credentialsKeyID(master) != kid {
		return "", "", "", errors.New("加密密钥不匹配（credentials.key / " + CredentialsKeyEnv + "）")
	}
	buf, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", "", "", errors.New("密文编码损坏")
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return "", "", "", fmt.Errorf("初始化 AES: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", fmt.Errorf("初始化 GCM: %w", err)
	}
	if len(buf) < gcm.NonceSize() {
		return "", "", "", errors.New("密文长度不足")
	}
	nonce, ciphertext := buf[:gcm.NonceSize()], buf[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, credentialsAAD(kid))
	if err != nil {
		return "", "", "", errors.New("密文损坏或密钥不匹配")
	}
	var p credentialPayload
	if err := json.Unmarshal(plain, &p); err != nil {
		return "", "", "", errors.New("密文内容损坏")
	}
	if p.Key == "" || p.Secret == "" || p.Passphrase == "" {
		return "", "", "", errors.New("密文缺少凭证字段")
	}
	return p.Key, p.Secret, p.Passphrase, nil
}

// loadCredentialsKey 读取主密钥：环境变量优先，其次 credentials.key。
// 文件不存在时返回 ErrCredentialsKeyMissing，由 SaveSettings 决定是否生成。
func (s *Store) loadCredentialsKey() ([]byte, error) {
	if raw := strings.TrimSpace(os.Getenv(CredentialsKeyEnv)); raw != "" {
		key, err := parseCredentialsKey(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", CredentialsKeyEnv, err)
		}
		return key, nil
	}
	path := s.path(credentialsKeyFile)
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCredentialsKeyMissing
		}
		return nil, fmt.Errorf("读取 %s: %w", credentialsKeyFile, err)
	}
	// 手工复制/解压可能带上宽松权限；尽量收紧，失败不阻断（Windows 等）。
	if fi, statErr := os.Stat(path); statErr == nil && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(path, 0o600)
	}
	key, err := parseCredentialsKey(string(b))
	if err != nil {
		return nil, fmt.Errorf("解析 %s: %w", credentialsKeyFile, err)
	}
	return key, nil
}

// ensureCredentialsKey 读取主密钥；不存在则生成并写盘（0600）。
// 只在保存凭证时调用，因此只读看板不会因为读设置而生成密钥文件。
func (s *Store) ensureCredentialsKey() ([]byte, error) {
	if raw := strings.TrimSpace(os.Getenv(CredentialsKeyEnv)); raw != "" {
		key, err := parseCredentialsKey(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", CredentialsKeyEnv, err)
		}
		return key, nil
	}
	if key, err := s.loadCredentialsKey(); err == nil {
		return key, nil
	} else if !errors.Is(err, ErrCredentialsKeyMissing) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成主密钥: %w", err)
	}
	path := s.path(credentialsKeyFile)
	data := []byte(credentialsKeyTag + base64.StdEncoding.EncodeToString(key) + "\n")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			// 另一个进程刚创建完：等它写完再读。
			for i := 0; i < 20; i++ {
				if k, rerr := s.loadCredentialsKey(); rerr == nil {
					return k, nil
				}
				time.Sleep(10 * time.Millisecond)
			}
			return nil, fmt.Errorf("读取 %s: 文件正被其他进程创建", credentialsKeyFile)
		}
		return nil, fmt.Errorf("创建 %s: %w", credentialsKeyFile, err)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("写入 %s: %w", credentialsKeyFile, werr)
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("同步 %s: %w", credentialsKeyFile, serr)
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("关闭 %s: %w", credentialsKeyFile, cerr)
	}
	return key, nil
}

// parseCredentialsKey 接受 base64（标准/raw/URL）或 64 位十六进制，
// 也接受带 "coinoption-key-v1:" 前缀的文件内容。
func parseCredentialsKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, credentialsKeyTag)
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("密钥为空")
	}
	for _, dec := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		if b, err := dec.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("密钥格式无效（需要 32 字节：base64 或 64 位十六进制）")
}

// credentialsKeyID 由主密钥派生短指纹，用于在解密前快速发现「用错密钥」。
func credentialsKeyID(master []byte) string {
	sum := sha256.Sum256(master)
	return hex.EncodeToString(sum[:6])
}

func credentialsAAD(kid string) []byte {
	return []byte(credentialsAADTag + kid)
}
