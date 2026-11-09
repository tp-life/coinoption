package store

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 落盘只允许密文：settings.json 里不能出现 Key/Secret/Passphrase 明文，
// 也不能再出现旧版的 apiKey/apiSecret/apiPassphrase 字段。
func TestCredentialsEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	v := DefaultSettings()
	v.APIKey, v.APISecret, v.APIPassphrase = "key-abcd1234", "super-secret-value", "pass-phrase-9"
	if err := s.SaveSettings(v); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	for _, secret := range []string{"key-abcd1234", "super-secret-value", "pass-phrase-9"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("settings.json 泄露了明文凭证 %q:\n%s", secret, raw)
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse settings.json: %v", err)
	}
	for _, legacy := range []string{"apiKey", "apiSecret", "apiPassphrase"} {
		if _, ok := doc[legacy]; ok {
			t.Fatalf("settings.json 仍含旧明文字段 %q", legacy)
		}
	}
	sealed, _ := doc["apiCredentials"].(string)
	if !strings.HasPrefix(sealed, "v1.") {
		t.Fatalf("apiCredentials 不是密文信封: %q", sealed)
	}

	// 主密钥文件 0600；settings.json 也是 0600。
	for name, want := range map[string]os.FileMode{
		"credentials.key": 0o600,
		"settings.json":   0o600,
	} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Fatalf("%s 权限 = %o，期望 %o", name, got, want)
		}
	}

	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if got.APIKey != "key-abcd1234" || got.APISecret != "super-secret-value" || got.APIPassphrase != "pass-phrase-9" {
		t.Fatalf("解密结果不符: %+v", got)
	}
	if got.CredsError != "" {
		t.Fatalf("正常解密不应有错误: %s", got.CredsError)
	}
}

// 密钥文件丢失：其他设置仍可加载，密文保留（不能被一次无关保存删掉），
// 且错误信息会提示如何恢复。
func TestCredentialsKeyMissingKeepsCiphertext(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	v := DefaultSettings()
	v.CapitalUSDT = 7777
	v.APIKey, v.APISecret, v.APIPassphrase = "key-lost-1", "secret-lost", "pass-lost"
	if err := s.SaveSettings(v); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "credentials.key")); err != nil {
		t.Fatalf("remove key: %v", err)
	}

	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings 不应整体失败: %v", err)
	}
	if !strings.Contains(got.CredsError, "无法解密") {
		t.Fatalf("应报告解密失败，实际 %q", got.CredsError)
	}
	if got.CapitalUSDT != 7777 {
		t.Fatalf("无关设置不应回落默认值: capital=%v", got.CapitalUSDT)
	}
	if got.APIKey != "" {
		t.Fatalf("解密失败时不能返回明文凭证")
	}
	if got.APICredentials == "" {
		t.Fatalf("解密失败时密文应保留在内存中")
	}

	// 保存其他设置：密文保留，且仍然没有明文。
	got.AutoTrade = true
	if err := s.SaveSettings(got); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if !strings.Contains(string(raw), got.APICredentials) {
		t.Fatalf("无关保存不应删除无法解密的密文")
	}
	for _, secret := range []string{"key-lost-1", "secret-lost", "pass-lost"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("settings.json 出现明文 %q", secret)
		}
	}

	// 显式清除（Web 的 clearApiKey 会同时清 APICredentials/CredsError）。
	got.APICredentials, got.CredsError = "", ""
	if err := s.SaveSettings(got); err != nil {
		t.Fatalf("clear SaveSettings: %v", err)
	}
	again, _ := s.LoadSettings()
	if again.APICredentials != "" || again.CredsError != "" {
		t.Fatalf("清除后不应再有密文/错误: %+v", again)
	}
}

// COINOPTION_MASTER_KEY 优先于 credentials.key；用它保存时不生成密钥文件。
func TestCredentialsMasterKeyEnv(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	t.Setenv(CredentialsKeyEnv, base64.StdEncoding.EncodeToString(key))

	s, _ := New(dir)
	v := DefaultSettings()
	v.APIKey, v.APISecret, v.APIPassphrase = "env-key-1", "env-secret", "env-pass"
	if err := s.SaveSettings(v); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.key")); !os.IsNotExist(err) {
		t.Fatalf("使用环境变量密钥时不应生成 credentials.key（err=%v）", err)
	}
	got, _ := s.LoadSettings()
	if got.APIKey != "env-key-1" || got.APISecret != "env-secret" || got.APIPassphrase != "env-pass" {
		t.Fatalf("环境变量密钥解密失败: %+v", got)
	}

	// 换成另一把密钥：必须解密失败，而不是解出垃圾或清空文件。
	other := make([]byte, 32)
	for i := range other {
		other[i] = byte(255 - i)
	}
	t.Setenv(CredentialsKeyEnv, base64.StdEncoding.EncodeToString(other))
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if !strings.Contains(got.CredsError, "不匹配") {
		t.Fatalf("错误密钥应提示不匹配，实际 %q", got.CredsError)
	}
	if got.APICredentials == "" {
		t.Fatalf("错误密钥时密文应保留")
	}
}

// 旧版明文 settings.json：读取后立即覆盖写回，明文被替换为密文。
func TestLegacyPlaintextCredentialsMigrated(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "capitalUsdt": 1234,
  "apiKey": "legacy-key-1",
  "apiSecret": "legacy-secret",
  "apiPassphrase": "legacy-pass"
}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	s, _ := New(dir)
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if got.APIKey != "legacy-key-1" || got.APISecret != "legacy-secret" || got.APIPassphrase != "legacy-pass" {
		t.Fatalf("旧版明文凭证未读入: %+v", got)
	}
	if got.CapitalUSDT != 1234 {
		t.Fatalf("旧版其他字段未保留: %v", got.CapitalUSDT)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	for _, secret := range []string{"legacy-key-1", "legacy-secret", "legacy-pass"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("迁移后 settings.json 仍有明文 %q:\n%s", secret, raw)
		}
	}
	if !strings.Contains(string(raw), "apiCredentials") {
		t.Fatalf("迁移后应有 apiCredentials 密文: %s", raw)
	}

	// 再读一次必须还能解出同样的凭证。
	again, _ := s.LoadSettings()
	if again.APIKey != "legacy-key-1" || again.APISecret != "legacy-secret" || again.APIPassphrase != "legacy-pass" {
		t.Fatalf("迁移后往返失败: %+v", again)
	}
}

// 旧版残缺凭证（只写一半）必须被清空并从文件中删除，绝不参与签名。
func TestLegacyPlaintextPartialCredsScrubbed(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"apiKey": "only-key", "apiSecret": ""}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	s, _ := New(dir)
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if got.APIKey != "" || got.APISecret != "" || got.APIPassphrase != "" {
		t.Fatalf("残缺明文凭证应清空: %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if strings.Contains(string(raw), "only-key") {
		t.Fatalf("残缺明文未被删除: %s", raw)
	}
	if strings.Contains(string(raw), "apiCredentials") {
		t.Fatalf("残缺凭证不应生成密文: %s", raw)
	}
}

// 密文被改动一个字节必须解密失败（GCM 认证），不能静默返回错误内容。
func TestCredentialsTamperDetected(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	v := DefaultSettings()
	v.APIKey, v.APISecret, v.APIPassphrase = "tamper-key", "tamper-secret", "tamper-pass"
	if err := s.SaveSettings(v); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	path := filepath.Join(dir, "settings.json")
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	sealed, _ := doc["apiCredentials"].(string)
	// 改动 base64 负载中段的一个字符（避开只有填充位的末尾，确保密文真的变了）。
	i := len(sealed) / 2
	repl := byte('A')
	if sealed[i] == 'A' {
		repl = 'B'
	}
	doc["apiCredentials"] = sealed[:i] + string(repl) + sealed[i+1:]
	out, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("write tampered: %v", err)
	}
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if got.CredsError == "" {
		t.Fatalf("篡改密文应被检测到")
	}
	if got.APIKey != "" {
		t.Fatalf("篡改后不能返回凭证")
	}
}

// 只加载、不保存凭证时不应创建 credentials.key（只读看板不能产生写副作用）。
func TestCredentialsKeyNotCreatedOnRead(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	if _, err := s.LoadSettings(); err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.key")); !os.IsNotExist(err) {
		t.Fatalf("读取设置不应生成 credentials.key（err=%v）", err)
	}
}

// 密钥丢失后重新填写凭证：使用新生成的密钥加密，旧的错误状态消失。
func TestCredentialsReentryAfterKeyLoss(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	v := DefaultSettings()
	v.APIKey, v.APISecret, v.APIPassphrase = "old-key-1", "old-secret", "old-pass"
	if err := s.SaveSettings(v); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "credentials.key")); err != nil {
		t.Fatalf("remove key: %v", err)
	}
	got, _ := s.LoadSettings()
	if got.CredsError == "" {
		t.Fatalf("应有解密错误")
	}

	got.APIKey, got.APISecret, got.APIPassphrase = "new-key-2", "new-secret", "new-pass"
	if err := s.SaveSettings(got); err != nil {
		t.Fatalf("重新保存: %v", err)
	}
	again, err := s.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if again.CredsError != "" {
		t.Fatalf("重填后不应再有解密错误: %s", again.CredsError)
	}
	if again.APIKey != "new-key-2" || again.APISecret != "new-secret" || again.APIPassphrase != "new-pass" {
		t.Fatalf("重填后的凭证未生效: %+v", again)
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.key")); err != nil {
		t.Fatalf("应生成新的 credentials.key: %v", err)
	}
}
