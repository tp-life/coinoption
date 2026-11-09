package main

import (
	"testing"

	"github.com/tp/coinoption/internal/store"
)

// live 只认真实平台仓位：历史 sim-local 纸面单不能污染实盘风控。
func TestBootLiveIgnoresPaperOrders(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := st.SaveSim(store.SimOrder{ID: "paper", State: "open", AmtUSDT: 2000}); err != nil {
		t.Fatalf("SaveSim: %v", err)
	}

	c := cliExec{mode: "live", storeDir: dir}
	_, ex, err := c.boot()
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	s := ex.State()
	if s.ExposureUSDT != 0 || s.OpenCount != 0 {
		t.Fatalf("live 不应恢复纸面单: %+v", s)
	}
}

// sim-local 仍要恢复纸面单，保持纸面风控连续。
func TestBootSimRestoresPaperOrders(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := st.SaveSim(store.SimOrder{ID: "paper", State: "open", AmtUSDT: 2000}); err != nil {
		t.Fatalf("SaveSim: %v", err)
	}

	c := cliExec{mode: "sim-local", storeDir: dir}
	_, ex, err := c.boot()
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	s := ex.State()
	if s.ExposureUSDT != 2000 || s.OpenCount != 1 {
		t.Fatalf("sim-local 应恢复纸面单: %+v", s)
	}
}

// --dump / --smoke / --optdebug 也应读取 settings.json 的凭证：
// Web 设置页填过 Key 后，不带 --key 也能查 DCY。
func TestResolveCLICredsFromSettings(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	s := store.DefaultSettings()
	s.APIKey, s.APISecret, s.APIPassphrase = "saved-key-1234", "saved-secret", "saved-pass"
	if err := st.SaveSettings(s); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	k, secret, pass := resolveCLICreds(dir, "", "", "")
	if k != "saved-key-1234" || secret != "saved-secret" || pass != "saved-pass" {
		t.Fatalf("应回落 settings.json 凭证: key=%q", k)
	}

	// 启动参数/环境变量优先。
	k, secret, pass = resolveCLICreds(dir, "flag-key", "flag-secret", "flag-pass")
	if k != "flag-key" || secret != "flag-secret" || pass != "flag-pass" {
		t.Fatalf("启动参数应优先: key=%q", k)
	}
}
