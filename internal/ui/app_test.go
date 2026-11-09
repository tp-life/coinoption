package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/tp/coinoption/internal/executor"
	"github.com/tp/coinoption/internal/market"
	"github.com/tp/coinoption/internal/okx"
	"github.com/tp/coinoption/internal/store"
	"github.com/tp/coinoption/internal/strategy"
)

// ─── fakes ───

type fakeFetcher struct{ snap *market.Snapshot }

func (f fakeFetcher) FetchSnapshot(string) (*market.Snapshot, error) { return f.snap, nil }

type fakeExec struct {
	optCalls     int
	dcdCalls     int
	lastInst     string
	lastSz       float64
	lastDCD      okx.DCDProduct
	auditRows    []store.AuditEvent
	autoFailRows []store.AutoFailure
	fail         error
	mode         executor.Mode
	settings     store.Settings
}

func (f *fakeExec) Mode() executor.Mode {
	if f.mode == "" {
		return executor.ModeSimLocal
	}
	return f.mode
}

func (f *fakeExec) LoadSettings() (store.Settings, error) {
	if f.settings == (store.Settings{}) {
		return store.DefaultSettings(), nil
	}
	return f.settings, nil
}

func (f *fakeExec) SaveSettings(v store.Settings) error {
	f.settings = v
	return nil
}
func (f *fakeExec) SubmitOption(instID string, sz, lim float64) (executor.Outcome, error) {
	f.optCalls++
	f.lastInst, f.lastSz = instID, sz
	if f.fail != nil {
		return executor.Outcome{}, f.fail
	}
	return executor.Outcome{Detail: "paper sell ok", Sim: true}, nil
}

func (f *fakeExec) SubmitOptionChecked(instID string, sz, lim, minAPR float64) (executor.Outcome, error) {
	return f.SubmitOption(instID, sz, lim)
}
func (f *fakeExec) SubmitDCDAdvisory(p okx.DCDProduct, amt float64) (executor.Outcome, error) {
	return f.SubmitDCD(p, amt)
}

func (f *fakeExec) SubmitOptionAdvisory(instID string, sz, lim float64) (executor.Outcome, error) {
	return f.SubmitOption(instID, sz, lim)
}

func (f *fakeExec) SubmitDCD(p okx.DCDProduct, amt float64) (executor.Outcome, error) {
	f.dcdCalls++
	f.lastDCD = p
	if f.fail != nil {
		return executor.Outcome{}, f.fail
	}
	return executor.Outcome{Detail: "paper dcd ok", Sim: true}, nil
}

func (f *fakeExec) AutoFailures() ([]store.AutoFailure, error) { return f.autoFailRows, nil }

func (f *fakeExec) RecordAutoFailure(fa store.AutoFailure) error {
	f.autoFailRows = store.PushAutoFailure(f.autoFailRows, fa, time.Now())
	return nil
}
func (f *fakeExec) Positions() (executor.PositionsView, error) {
	return executor.PositionsView{
		GeneratedAt: time.Now(), Mode: executor.ModeSimLocal,
		Guard: executor.GuardState{OpenCount: 1, ExposureUSDT: 100,
			Limits: executor.DefaultLimits()},
		Sim: []store.SimOrder{{
			ID: "sim-dcd-1", Kind: "dcd", ProductID: "BTC-USDT-261106-80000-C",
			Amt: 0.01, InvestCcy: "BTC", State: "open",
		}},
	}, nil
}
func (f *fakeExec) Audit(n int) ([]store.AuditEvent, error) { return f.auditRows, nil }

func (f *fakeExec) State() executor.GuardState {
	l := executor.DefaultLimits()
	return executor.GuardState{
		OpenCount:     0,
		ExposureUSDT:  0,
		RemainingUSDT: l.TotalExposureUSDT,
		DayRemaining:  l.MaxSessionsPerDay,
		Limits:        l,
	}
}

// ─── helpers ───

func buildTestSnap() *market.Snapshot {
	now := time.Now()
	mk := func(action strategy.Action, pid string, optMatched bool) strategy.Decision {
		side := rune('C')
		if strings.HasSuffix(pid, "-P") {
			side = 'P'
		}
		return strategy.Decision{
			Action:       action,
			ReasonCode:   "test",
			SuggestedAmt: 100,
			Ts:           now,
			Row: strategy.MatchRow{
				ProductID: pid, Uly: "BTC-USD", OptType: side, Strike: 80000,
				InvestCcy: "USDT", DcyAPR: 0.3, OptAPR: 0.6, Diff: 0.3,
				Days: 10, ExpTime: now.Add(10 * 24 * time.Hour),
				OptMatched: optMatched, OptInstID: "BTC-USD-261106-80000-C",
				OptBidPx: "1200", OptAskPx: "1250",
			},
		}
	}
	snap := &market.Snapshot{
		At: now, Uly: "BTC-USDT", OptionUly: "BTC-USD", SpotPrice: 79500,
		OptionCount: 100, DcdCount: 2, DCYAvailable: true,
		Decisions: []strategy.Decision{
			mk(strategy.ActionBuyOption, "BTC-USDT-261106-80000-C", true),
			mk(strategy.ActionSubscribeDual, "BTC-USDT-261106-80000-P", false),
		},
		Products: map[string]okx.DCDProduct{
			"BTC-USDT-261106-80000-P": {
				ProductID: "BTC-USDT-261106-80000-P", BaseCcy: "BTC", QuoteCcy: "USDT",
				NotionalCcy: "USDT", OptType: "P", Strike: okx.FlexReal(80000),
				AbsYield: okx.FlexReal(0.005), AnnualizedYield: okx.FlexReal(0.18),
				MinSize: okx.FlexReal(10), MaxSize: okx.FlexReal(100000),
				ExpTime: okx.FlexInt(now.Add(10 * 24 * time.Hour).UnixMilli()),
			},
		},
	}
	return snap
}

func key(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }
func enter() tea.KeyMsg     { return tea.KeyMsg{Type: tea.KeyEnter} }
func esc() tea.KeyMsg       { return tea.KeyMsg{Type: tea.KeyEsc} }
func down() tea.KeyMsg      { return tea.KeyMsg{Type: tea.KeyDown} }

func bootApp(t *testing.T) (App, *fakeExec) {
	t.Helper()
	fe := &fakeExec{auditRows: []store.AuditEvent{
		{Ts: time.Now(), Event: "reject", Subject: "BTC-USD-261106-80000-C",
			Reason: "exposure_cap", Mode: "sim-local"},
		{Ts: time.Now(), Event: "submit", Subject: "BTC-USDT-261106-80000-P",
			AmtUSDT: 100, Mode: "sim-local"},
	}}
	a := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, _ = m.Update(snapMsg{snap: buildTestSnap()})
	app, ok := m.(App)
	if !ok {
		t.Fatal("Update 返回类型不是 App")
	}
	if len(app.table.Rows()) != len(app.refs) {
		t.Fatalf("表格行 %d ≠ refs %d", len(app.table.Rows()), len(app.refs))
	}
	return app, fe
}

func runCmd(t *testing.T, c tea.Cmd) tea.Msg {
	t.Helper()
	if c == nil {
		return nil
	}
	return c()
}

// ─── tests ───

func TestTUIOrderOptionConfirmFlow(t *testing.T) {
	app, fe := bootApp(t)

	// 第一行 = buy_option → o 打开数量输入
	m, _ := app.Update(key('o'))
	app = m.(App)
	if !app.inputMode {
		t.Fatal("按 o 应进入数量输入")
	}
	if app.draft == nil || app.draft.instID != "BTC-USD-261106-80000-C" {
		t.Fatalf("草稿不符: %+v", app.draft)
	}

	// Enter → 二次确认
	m, _ = app.Update(enter())
	app = m.(App)
	if app.inputMode || app.draft == nil || app.draft.sz != 1 {
		t.Fatalf("确认页状态异常: input=%v draft=%+v", app.inputMode, app.draft)
	}
	if !strings.Contains(app.View(), "二次确认") {
		t.Fatal("确认面板未渲染")
	}

	// y → 提交
	m, cmd := app.Update(key('y'))
	app = m.(App)
	if app.draft != nil {
		t.Fatal("确认后应清空草稿（防重复提交）")
	}
	msg, ok := runCmd(t, cmd).(orderResultMsg)
	if !ok || msg.err != nil {
		t.Fatalf("提交结果异常: %+v", msg)
	}
	// 再按 y 不应重复提交
	if _, cmd2 := app.Update(key('y')); cmd2 != nil {
		t.Fatal("确认页关闭后 y 不应再触发提交")
	}
	if fe.optCalls != 1 || fe.lastInst != "BTC-USD-261106-80000-C" || fe.lastSz != 1 {
		t.Fatalf("执行器调用不符: calls=%d inst=%s sz=%v", fe.optCalls, fe.lastInst, fe.lastSz)
	}
}

func TestTUIOrderDCDConfirmFlow(t *testing.T) {
	app, fe := bootApp(t)

	// 移到第二行（subscribe_dual）→ d
	m, _ := app.Update(down())
	app = m.(App)
	m, _ = app.Update(key('d'))
	app = m.(App)
	if !app.inputMode || app.draft == nil || app.draft.kind != "dcd" {
		t.Fatalf("d 应打开 DCD 输入: %+v", app.draft)
	}
	m, _ = app.Update(enter())
	app = m.(App)
	if app.draft == nil || app.draft.amt != 100 {
		t.Fatalf("DCD 草稿金额不符: %+v", app.draft)
	}
	m, cmd := app.Update(key('y'))
	_ = m
	msg, ok := runCmd(t, cmd).(orderResultMsg)
	if !ok || msg.err != nil || fe.dcdCalls != 1 {
		t.Fatalf("DCD 提交异常: %+v calls=%d", msg, fe.dcdCalls)
	}
}

func TestTUIWrongRowRejected(t *testing.T) {
	app, fe := bootApp(t)
	// 第一行是 buy_option，按 d 应拒绝。
	m, _ := app.Update(key('d'))
	app = m.(App)
	if app.inputMode || app.draft != nil {
		t.Fatal("非 subscribe_dual 行不应进入下单流")
	}
	if !app.flashIsErr || fe.dcdCalls != 0 {
		t.Fatalf("应给出错误提示: flash=%q", app.flash)
	}
}

func TestTUIPositionsView(t *testing.T) {
	app, _ := bootApp(t)
	m, cmd := app.Update(key('p'))
	app = m.(App)
	if app.view != viewPositions {
		t.Fatal("p 应切到持仓视图")
	}
	// 异步刷新：先渲染 loading，再把 positionsMsg 回灌。
	if !strings.Contains(app.View(), "读取持仓") {
		t.Fatalf("持仓视图应显示加载态:\n%s", app.View())
	}
	m, _ = app.Update(runCmd(t, cmd))
	app = m.(App)
	v := app.View()
	if !strings.Contains(v, "sim-dcd-1") || !strings.Contains(v, "模式 sim-local") {
		t.Fatalf("持仓视图内容缺失:\n%s", v)
	}
	m, _ = app.Update(key('p'))
	app = m.(App)
	if app.view != viewTable {
		t.Fatal("再按 p 应回到决策视图")
	}
}

func TestTUIBestLine(t *testing.T) {
	app, _ := bootApp(t)
	if !strings.Contains(app.View(), "本轮策略空仓") {
		t.Fatalf("没有 dcy_ok 时应显示空仓:\n%s", app.View())
	}
	app.snap.Decisions[1].ReasonCode = strategy.ReasonDCYOK
	app.snap.Decisions[1].Score = 0.02
	app.snap.Decisions[1].Delta = 0.20
	v := app.View()
	if !strings.Contains(v, "本轮最优目标价 80000 USDT") || !strings.Contains(v, "score 0.0200") {
		t.Fatalf("最优目标价行缺失:\n%s", v)
	}
}

func TestTUIGuideViewTargetPrice(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(key('?'))
	app = m.(App)
	if app.view != viewGuide {
		t.Fatal("? 应切到策略说明视图")
	}
	v := app.View()
	for _, want := range []string{"策略说明", "目标价怎么选", "OKX", "Delta", "score"} {
		if !strings.Contains(v, want) {
			t.Fatalf("策略说明缺少 %q:\n%s", want, v)
		}
	}
	m, _ = app.Update(esc())
	app = m.(App)
	if app.view != viewTable {
		t.Fatal("Esc 应从策略说明回到决策视图")
	}
}

func TestTUIEscCancelsOrder(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(key('o'))
	app = m.(App)
	m, _ = app.Update(esc())
	app = m.(App)
	if app.inputMode || app.draft != nil {
		t.Fatal("Esc 应取消下单流")
	}
}

func TestTUIAuditView(t *testing.T) {
	app, _ := bootApp(t)
	m, cmd := app.Update(key('l'))
	app = m.(App)
	if app.view != viewAudit {
		t.Fatal("l 应切到日志视图")
	}
	if !strings.Contains(app.View(), "读取审计日志") {
		t.Fatalf("日志页应显示加载态:\n%s", app.View())
	}
	m, _ = app.Update(runCmd(t, cmd))
	app = m.(App)
	v := app.View()
	for _, want := range []string{"reject", "exposure_cap", "submit", "100.00 USDT"} {
		if !strings.Contains(v, want) {
			t.Fatalf("日志页缺少 %q:\n%s", want, v)
		}
	}
}

func TestTUIAuditEmpty(t *testing.T) {
	fe := &fakeExec{} // 无审计事件
	a := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, _ = m.Update(snapMsg{snap: buildTestSnap()})
	app := m.(App)
	m, cmd := app.Update(key('4'))
	app = m.(App)
	m, _ = app.Update(runCmd(t, cmd))
	app = m.(App)
	if v := app.View(); !strings.Contains(v, "暂无审计事件") {
		t.Fatalf("空日志应显示占位而非加载态:\n%s", v)
	}
}

func TestTUIFetchErrorKeepsSnapshot(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(snapMsg{err: errors.New("boom: timeout")})
	app = m.(App)
	if app.snap == nil {
		t.Fatal("刷新失败不应清空上次快照")
	}
	if len(app.table.Rows()) == 0 {
		t.Fatal("刷新失败后表格应保留旧行")
	}
	if v := app.View(); !strings.Contains(v, "刷新失败") || !strings.Contains(v, "上次数据") {
		t.Fatalf("应显式标注降级:\n%s", v)
	}
}

// ─── 弹窗选择（标的 / 到期日） ───

func TestTUIUnderlyingPicker(t *testing.T) {
	app, _ := bootApp(t)

	// u → 弹窗，当前标的（BTC）预选中
	m, _ := app.Update(key('u'))
	app = m.(App)
	if app.picker != pickerUnderlying {
		t.Fatal("u 应打开标的弹窗")
	}
	if !strings.Contains(app.View(), "选择标的") {
		t.Fatalf("标的弹窗未渲染:\n%s", app.View())
	}
	// ↓ → ETH-USDT → Enter
	m, _ = app.Update(down())
	app = m.(App)
	m, cmd := app.Update(enter())
	app = m.(App)
	if app.picker != pickerNone {
		t.Fatal("确认后应关闭弹窗")
	}
	if app.uly != "ETH-USDT" {
		t.Fatalf("应切换到 ETH-USDT，实际 %s", app.uly)
	}
	if cmd == nil {
		t.Fatal("切换标的后应触发刷新命令")
	}
	// Esc 取消不改标的
	m, _ = app.Update(key('u'))
	app = m.(App)
	m, _ = app.Update(esc())
	app = m.(App)
	if app.picker != pickerNone || app.uly != "ETH-USDT" {
		t.Fatalf("Esc 应取消弹窗且不改标的: picker=%v uly=%s", app.picker, app.uly)
	}
}

func TestTUIExpiryPickerSelectDay(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(key('e'))
	app = m.(App)
	if app.picker != pickerExpiry {
		t.Fatal("e 应打开到期弹窗")
	}
	v := app.View()
	if !strings.Contains(v, "选择到期日") || !strings.Contains(v, "全部（不过滤）") || !strings.Contains(v, "手动输入日期") {
		t.Fatalf("到期弹窗内容不完整:\n%s", v)
	}
	// 第 0 项「全部」→ ↓ 到第一个到期日 → Enter
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	want := buildTestSnap().Decisions[0].Row.ExpTime.UTC().Format("2006-01-02")
	if app.expFilter.UTC().Format("2006-01-02") != want {
		t.Fatalf("expFilter 应为 %s，实际 %v", want, app.expFilter)
	}
	// 测试快照两笔决策同日 → 过滤后仍为 2 行
	if len(app.snap.Decisions) != 2 {
		t.Fatalf("同日决策应保留 2 条，实际 %d", len(app.snap.Decisions))
	}
}

func TestTUISidePickerFilter(t *testing.T) {
	app, _ := bootApp(t)

	// t → 方向弹窗，当前「全部」预选中。
	m, _ := app.Update(key('t'))
	app = m.(App)
	if app.picker != pickerSide {
		t.Fatal("t 应打开方向弹窗")
	}
	v := app.View()
	for _, want := range []string{"选择方向", "全部方向", "CALL 看涨（高卖）", "PUT 看跌（低买）"} {
		if !strings.Contains(v, want) {
			t.Fatalf("方向弹窗缺少 %q:\n%s", want, v)
		}
	}

	// ↓↓ → PUT → Enter。
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	if app.sideFilter != 'P' {
		t.Fatalf("sideFilter 应为 P，实际 %q", app.sideFilter)
	}
	if len(app.snap.Decisions) != 1 || app.snap.Decisions[0].Row.OptType != 'P' {
		t.Fatalf("PUT 过滤后应只剩 1 条 PUT 决策，实际 %d", len(app.snap.Decisions))
	}
	if len(app.refs) != 1 {
		t.Fatalf("PUT 过滤后应只剩 1 行，实际 %d", len(app.refs))
	}
	if !strings.Contains(app.View(), "BTC-USDT · PUT") {
		t.Fatalf("组合摘要应显示 BTC-USDT · PUT:\n%s", app.View())
	}

	// Esc → 清除方向筛选，恢复全部。
	m, _ = app.Update(esc())
	app = m.(App)
	if app.sideFilter != 0 || len(app.refs) != 2 {
		t.Fatalf("Esc 应清空方向筛选，实际 side=%q refs=%d", app.sideFilter, len(app.refs))
	}
}

func TestTUISideAndExpiryCombo(t *testing.T) {
	app, _ := bootApp(t)

	// 方向 → CALL
	m, _ := app.Update(key('t'))
	app = m.(App)
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	if app.sideFilter != 'C' {
		t.Fatalf("sideFilter 应为 C，实际 %q", app.sideFilter)
	}

	// 到期 → 第一个可用到期日
	m, _ = app.Update(key('e'))
	app = m.(App)
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	if app.expFilter.IsZero() {
		t.Fatal("expFilter 应生效")
	}
	if len(app.snap.Decisions) != 1 || len(app.refs) != 1 {
		t.Fatalf("CALL + 同日应只剩 1 行，实际 decisions=%d refs=%d", len(app.snap.Decisions), len(app.refs))
	}
	if !strings.Contains(app.View(), "BTC-USDT · CALL · ") {
		t.Fatalf("组合摘要应显示 CALL + 到期日:\n%s", app.View())
	}

	// 方向弹窗计数应叠加到期筛选：CALL 1 行 / PUT 1 行 / 全部 2 行。
	m, _ = app.Update(key('t'))
	app = m.(App)
	v := app.View()
	if !strings.Contains(v, "CALL 看涨（高卖）  1 行") || !strings.Contains(v, "PUT 看跌（低买）  1 行") {
		t.Fatalf("方向弹窗计数未叠加到期筛选:\n%s", v)
	}
	m, _ = app.Update(esc())
	app = m.(App)

	// Esc 清除全部筛选。
	m, _ = app.Update(esc())
	app = m.(App)
	if app.sideFilter != 0 || !app.expFilter.IsZero() || len(app.refs) != 2 {
		t.Fatalf("Esc 应清除全部筛选: side=%q exp=%v refs=%d", app.sideFilter, app.expFilter, len(app.refs))
	}
}

func TestTUIExpiryManualInput(t *testing.T) {
	app, _ := bootApp(t)
	// e → 弹窗 → 选择「手动输入日期…」
	m, _ := app.Update(key('e'))
	app = m.(App)
	for i := 0; i < 6; i++ { // 指针饱和到最后一项
		m, _ = app.Update(down())
		app = m.(App)
	}
	m, _ = app.Update(enter())
	app = m.(App)
	if !app.expMode {
		t.Fatal("「手动输入日期…」应打开到期输入面板")
	}
	v := app.View()
	if !strings.Contains(v, "到期时间筛选") || !strings.Contains(v, "可用到期") {
		t.Fatalf("到期输入面板未渲染:\n%s", v)
	}
	app.expInput.SetValue("2026-11-06")
	m, _ = app.Update(enter())
	app = m.(App)
	if !app.expFilter.Equal(time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("expFilter 应为 2026-11-06T08:00Z，实际 %v", app.expFilter)
	}
}

func TestTUIExpiryFilterFlow(t *testing.T) {
	app, _ := bootApp(t)

	// 默认：expFilter 为零 → 不过滤，保留全量决策。
	m, _ := app.Update(snapMsg{snap: buildTestSnap()})
	app = m.(App)
	if len(app.snap.Decisions) != 2 {
		t.Fatalf("默认应保留全量决策，实际 %d", len(app.snap.Decisions))
	}

	// e → 弹窗 → 手动输入 → 回车确认 → expFilter 生效。
	m, _ = app.Update(key('e'))
	app = m.(App)
	for i := 0; i < 6; i++ {
		m, _ = app.Update(down())
		app = m.(App)
	}
	m, _ = app.Update(enter())
	app = m.(App)
	if !app.expMode {
		t.Fatal("应进入到期输入")
	}
	app.expInput.SetValue("2026-11-06")
	m, _ = app.Update(enter())
	app = m.(App)
	if app.expMode {
		t.Fatal("回车后应退出到期输入")
	}
	if !app.expFilter.Equal(time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("expFilter 应为 2026-11-06T08:00Z，实际 %v", app.expFilter)
	}

	// 新快照按到期日过滤 → 决策清空（测试快照的到期是 now+10d，不命中 2026-11-06）。
	m, _ = app.Update(snapMsg{snap: buildTestSnap()})
	app = m.(App)
	if len(app.snap.Decisions) != 0 {
		t.Fatalf("按到期过滤后决策应清空，实际 %d", len(app.snap.Decisions))
	}

	// 非法输入 → 保持无过滤、给出错误提示。
	app2, _ := bootApp(t)
	m2, _ := app2.Update(key('e'))
	app2 = m2.(App)
	for i := 0; i < 6; i++ {
		m2, _ = app2.Update(down())
		app2 = m2.(App)
	}
	m2, _ = app2.Update(enter())
	app2 = m2.(App)
	if !app2.expMode {
		t.Fatal("app2 应进入到期输入")
	}
	app2.expInput.SetValue("not-a-date")
	m2, _ = app2.Update(enter())
	app2 = m2.(App)
	if app2.expMode || !app2.expFilter.IsZero() {
		t.Fatalf("非法到期输入应保持无过滤: expMode=%v expFilter=%v", app2.expMode, app2.expFilter)
	}
	if !app2.flashIsErr {
		t.Fatalf("非法到期输入应给出错误提示: %q", app2.flash)
	}
}

func TestTUIExpiryClearRestoresRows(t *testing.T) {
	app, _ := bootApp(t)
	if len(app.refs) != 2 {
		t.Fatalf("初始行数 %d", len(app.refs))
	}
	// 应用 2026-11-06 与测试快照（now+10d）不匹配 → 0 行
	m, _ := app.Update(key('e'))
	app = m.(App)
	for i := 0; i < 6; i++ {
		m, _ = app.Update(down())
		app = m.(App)
	}
	m, _ = app.Update(enter())
	app = m.(App)
	app.expInput.SetValue("2026-11-06")
	m, _ = app.Update(enter())
	app = m.(App)
	m, _ = app.Update(snapMsg{snap: buildTestSnap()})
	app = m.(App)
	if len(app.refs) != 0 {
		t.Fatalf("筛选后应为 0 行，实际 %d", len(app.refs))
	}
	if !strings.Contains(app.View(), "无匹配行") {
		t.Fatalf("空表格应有提示:\n%s", app.View())
	}
	// Esc 清除筛选 → 恢复全量
	m, _ = app.Update(esc())
	app = m.(App)
	if !app.expFilter.IsZero() {
		t.Fatalf("Esc 应清除 expFilter，实际 %v", app.expFilter)
	}
	if len(app.refs) != 2 {
		t.Fatalf("清除后应恢复 2 行，实际 %d", len(app.refs))
	}
}

func TestTUIExpiryBarDays(t *testing.T) {
	app, _ := bootApp(t)
	if len(app.expiryCounts()) == 0 {
		t.Fatal("expiryCounts 不应为空")
	}
	if v := app.View(); !strings.Contains(v, "全部") {
		t.Fatalf("到期快捷栏应显示「全部」:\n%s", v)
	}
}

func TestTUIDetailLineShowsReason(t *testing.T) {
	app, _ := bootApp(t)
	v := app.View()
	for _, want := range []string{"原因 test", "偏差", "BTC-USD-261106-80000-C"} {
		if !strings.Contains(v, want) {
			t.Fatalf("选中行详情应包含 %q:\n%s", want, v)
		}
	}
}

func TestTUIDecisionLabelsShowSideAndAction(t *testing.T) {
	app, _ := bootApp(t)
	v := app.View()
	for _, want := range []string{
		"方向", "操作", // 列头
		"CALL", "PUT", // T 列展示方向名称
		"卖CALL", "申购低买", // 操作列明确买/卖
		"卖出CALL（开空收权利金）", // 详情行一句话方向
		"SELL", "仅卖期权",   // 明确 SELL 语义
	} {
		if !strings.Contains(v, want) {
			t.Fatalf("界面应包含 %q:\n%s", want, v)
		}
	}
}

func TestTUIOptionRowsShowSell(t *testing.T) {
	app, _ := bootApp(t)
	snap := buildTestSnap()
	snap.OptionRows = []strategy.OptionRow{
		{InstID: "BTC-USD-261106-80000-C", OptType: 'C', OptAPR: 0.5, APRValid: true, BidPx: "0.02",
			Strike: 80000, SpotPx: 79500, StrikeDiff: 500, StrikeDiffPct: 0.63, Days: 10},
	}
	m, _ := app.Update(snapMsg{snap: snap})
	app = m.(App)
	// 决策页只渲染 DCY 决策（2 条），期权链不再混排进来。
	if rows := app.table.Rows(); len(rows) != 2 {
		t.Fatalf("决策页应只渲染 2 条决策，实际 %d", len(rows))
	}
	// 按 2 切到完整期权链页。
	m, _ = app.Update(key('2'))
	app = m.(App)
	if app.view != viewChain {
		t.Fatal("2 应切到期权链视图")
	}
	rows := app.table.Rows()
	if len(rows) != 1 {
		t.Fatalf("期权链页应渲染 1 条期权，实际 %d", len(rows))
	}
	if !strings.Contains(rows[0][0], "卖出期权") {
		t.Fatalf("期权链行的操作列应为「卖出期权」（SELL），实际 %q", rows[0][0])
	}
	// 按 1 回决策页，行数恢复为决策数。
	m, _ = app.Update(key('1'))
	app = m.(App)
	if app.view != viewTable || len(app.table.Rows()) != 2 {
		t.Fatalf("1 应回到决策页（2 条），实际 view=%v rows=%d", app.view, len(app.table.Rows()))
	}
}

func TestTUIColumnsFitWidth(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	app = m.(App)
	fit := func(view string) {
		total := 0
		for _, c := range app.table.Columns() {
			total += c.Width + 2 // 单元格左右内边距各 1
		}
		if total > 120 {
			t.Fatalf("%s视图在终端 120 宽时列宽总和 %d 超宽", view, total)
		}
	}
	fit("决策")
	// 期权链视图多一列「最新」，同样必须在 120 宽内铺得下。
	m, _ = app.Update(key('2'))
	app = m.(App)
	fit("期权链")
}

// 每行单元格数必须与列数一致：少了会被 bubbles table 静默错位，
// 期权链新增「最新」列后尤其容易漏。
func TestTUIRowCellsMatchColumns(t *testing.T) {
	app, _ := bootApp(t)
	check := func(view string) {
		cols := len(app.table.Columns())
		rows := app.table.Rows()
		if len(rows) == 0 {
			t.Fatalf("%s视图没有行，测试数据失效", view)
		}
		for i, r := range rows {
			if len(r) != cols {
				t.Fatalf("%s视图第 %d 行有 %d 个单元格，列数 %d", view, i, len(r), cols)
			}
		}
	}
	check("决策")

	// 测试快照默认没有期权链，补一条「仅 last 价」的 _UM 合约再验期权链视图。
	snap := buildTestSnap()
	snap.OptionRows = []strategy.OptionRow{{
		InstID: "BTC-USD_UM-261113-70000-P", Uly: "BTC-USD_UM", OptType: 'P',
		Strike: 70000, BidPx: "", AskPx: "", LastPx: "260",
		Days: 10, SettleCcy: "USD", SpotPx: 76000,
	}}
	m, _ := app.Update(snapMsg{snap: snap})
	app = m.(App)
	m, _ = app.Update(key('2'))
	app = m.(App)
	check("期权链")
}

// ─── Settings / 自动执行 ───

func TestTUISettingsToggleAuto(t *testing.T) {
	app, fe := bootApp(t)
	m, _ := app.Update(key('5'))
	app = m.(App)
	if app.view != viewSettings {
		t.Fatal("5 应切到设置页")
	}
	if !strings.Contains(app.View(), "自动执行") {
		t.Fatalf("设置页缺少自动执行项:\n%s", app.View())
	}
	m, _ = app.Update(key('a'))
	app = m.(App)
	if !app.autoOn || !fe.settings.AutoTrade {
		t.Fatalf("开启自动执行后未生效/未持久化: auto=%v saved=%v", app.autoOn, fe.settings.AutoTrade)
	}
	m, _ = app.Update(key('a'))
	app = m.(App)
	if app.autoOn || fe.settings.AutoTrade {
		t.Fatal("再次按 a 应关闭并持久化")
	}
}

func TestTUISettingsThresholdAdjust(t *testing.T) {
	app, fe := bootApp(t)
	m, _ := app.Update(key('5'))
	app = m.(App)
	m, _ = app.Update(key(']'))
	app = m.(App)
	m, _ = app.Update(key(']'))
	app = m.(App)
	if app.settings.MinOptionEdgePP != 30 || app.params.MinOptionEdge != 0.30 {
		t.Fatalf("阈值调整不符: pp=%v edge=%v", app.settings.MinOptionEdgePP, app.params.MinOptionEdge)
	}
	if fe.settings.MinOptionEdgePP != 30 {
		t.Fatalf("阈值未持久化: %+v", fe.settings)
	}
	// 下限保护
	for i := 0; i < 10; i++ {
		m, _ = app.Update(key('['))
		app = m.(App)
	}
	if app.settings.MinOptionEdgePP != 5 {
		t.Fatalf("阈值下限应夹到 5pp，实际 %v", app.settings.MinOptionEdgePP)
	}
}

func TestTUIAutoExecutesDCDCandidate(t *testing.T) {
	fe := &fakeExec{settings: store.Settings{MinOptionEdgePP: 20, MaxStrikeGapPct: 0.5, AutoTrade: true}}
	a := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	if !a.autoOn {
		t.Fatal("sim 模式应沿用持久化的自动执行开关")
	}
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, cmd := m.Update(snapMsg{snap: buildTestSnap()})
	app := m.(App)
	if cmd == nil {
		t.Fatal("自动执行应产生提交命令")
	}
	msg, ok := runCmd(t, cmd).(orderResultMsg)
	if !ok || msg.err != nil {
		t.Fatalf("自动提交结果异常: %+v", msg)
	}
	if fe.dcdCalls != 1 || fe.lastDCD.ProductID != "BTC-USDT-261106-80000-P" {
		t.Fatalf("应自动申购 DCY: calls=%d prod=%s", fe.dcdCalls, fe.lastDCD.ProductID)
	}
	if app.autoNote == "" {
		t.Fatalf("自动执行说明未记录")
	}
	// 成功回执后才计入次数并写去重表。
	m, _ = app.Update(msg)
	app = m.(App)
	if app.autoCount != 1 || !app.autoDone["dcd|BTC-USDT-261106-80000-P"] {
		t.Fatalf("成功回执后应计数并去重: count=%d done=%v", app.autoCount, app.autoDone)
	}

	// 冷却期内不重复；冷却结束后同产品也不重复。
	m, cmd = app.Update(snapMsg{snap: buildTestSnap()})
	app = m.(App)
	if cmd != nil {
		t.Fatal("冷却期内不应再次自动提交")
	}
	app.autoSince = time.Now().Add(-2 * time.Minute)
	m, cmd = app.Update(snapMsg{snap: buildTestSnap()})
	app = m.(App)
	if cmd != nil || fe.dcdCalls != 1 {
		t.Fatalf("同一产品不应自动重复下单: cmd=%v calls=%d", cmd != nil, fe.dcdCalls)
	}
	if !strings.Contains(app.autoNote, "自动等待") {
		t.Fatalf("应记录等待原因: %q", app.autoNote)
	}
}

func TestTUIAutoSkipsOptionWhenCapTooSmall(t *testing.T) {
	// 期权行在前但单笔 2000 USDT < 1 张（按 1 BTC/张 构造）→ 应跳过期权，落到 DCY。
	fe := &fakeExec{settings: store.Settings{MinOptionEdgePP: 20, MaxStrikeGapPct: 0.5, AutoTrade: true}}
	snap := buildTestSnap()
	snap.Decisions[0].Row.OptCtVal = 1 // 1 BTC/张：79,500 > 单笔 2000
	a := New(fakeFetcher{snap: snap}, fe, "BTC-USDT")
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, cmd := m.Update(snapMsg{snap: snap})
	if cmd == nil {
		t.Fatal("应产生自动提交命令")
	}
	if fe.optCalls != 0 {
		t.Fatal("单笔额度不足 1 张时不应卖期权")
	}
	_ = m
}

func TestTUILiveAutoRequiresConfirm(t *testing.T) {
	fe := &fakeExec{mode: executor.ModeLive}
	a := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, _ = m.Update(snapMsg{snap: buildTestSnap()})
	app := m.(App)
	m, _ = app.Update(key('5'))
	app = m.(App)
	m, _ = app.Update(key('a'))
	app = m.(App)
	if app.autoOn || !app.liveConfirmAuto {
		t.Fatal("live 模式开启自动执行应先进入二次确认")
	}
	if !strings.Contains(app.View(), "开启实盘自动执行") {
		t.Fatalf("缺少 live 确认面板:\n%s", app.View())
	}
	m, _ = app.Update(key('y'))
	app = m.(App)
	if !app.autoOn || app.liveConfirmAuto {
		t.Fatal("y 确认后应开启自动执行")
	}
	if !fe.settings.AutoTrade {
		t.Fatal("确认后应持久化开关")
	}
}

func TestTUILiveAutoForcedOffOnStartup(t *testing.T) {
	fe := &fakeExec{mode: executor.ModeLive,
		settings: store.Settings{MinOptionEdgePP: 20, MaxStrikeGapPct: 0.5, AutoTrade: true}}
	a := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	if a.autoOn {
		t.Fatal("live 启动必须强制关闭自动执行")
	}
	if fe.settings.AutoTrade {
		t.Fatal("强制关闭应同步落盘，避免下次静默开启")
	}
	if !strings.Contains(a.flash, "强制关闭") {
		t.Fatalf("应提示强制关闭: %q", a.flash)
	}
}

// 真实 executor（sim-local + 临时 store）上的自动执行集成测试：
// 锁定 UI→executor→guard→store 的契约，而不是 fake 行为。
func TestTUIAutoIntegrationWithExecutor(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ex := executor.New(executor.ModeSimLocal, nil, executor.NewGuard(executor.DefaultLimits()), st,
		func(ccy string) (float64, error) { return 79500, nil })
	if err := ex.SaveSettings(store.Settings{
		MinOptionEdgePP: 20, MaxStrikeGapPct: 0.5, AutoTrade: true,
	}); err != nil {
		t.Fatal(err)
	}

	a := New(fakeFetcher{snap: buildTestSnap()}, ex, "BTC-USDT")
	if !a.autoOn {
		t.Fatal("应从 settings.json 载入自动执行开关")
	}
	m, _ := a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, cmd := m.Update(snapMsg{snap: buildTestSnap()})
	if cmd == nil {
		t.Fatal("自动执行应产生提交命令")
	}
	msg := runCmd(t, cmd)
	if res, ok := msg.(orderResultMsg); !ok || res.err != nil {
		t.Fatalf("自动提交失败: %+v", msg)
	}

	pos, err := ex.Positions()
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.Sim) != 1 || pos.Sim[0].Kind != "dcd" {
		t.Fatalf("应落一笔纸面 DCY 单: %+v", pos.Sim)
	}
	if pos.Guard.ExposureUSDT <= 0 || pos.Guard.OpenCount != 1 {
		t.Fatalf("风控未登记: %+v", pos.Guard)
	}
	audit, err := ex.Audit(10)
	if err != nil || len(audit) == 0 {
		t.Fatalf("缺少审计记录: %+v err=%v", audit, err)
	}

	// 模拟进程重启：新 App 应从在持纸面单播种去重表，不再对同产品自动下单。
	app2 := New(fakeFetcher{snap: buildTestSnap()}, ex, "BTC-USDT")
	m, _ = app2.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m, cmd = m.Update(snapMsg{snap: buildTestSnap()})
	if cmd != nil {
		t.Fatal("重启后不应重复自动申购同一产品")
	}
	if pos2, _ := ex.Positions(); len(pos2.Sim) != 1 {
		t.Fatalf("不应新增纸面单: %d", len(pos2.Sim))
	}
}

// 方向/本位筛选切换后写入 settings.json（重启恢复）。
func TestTUIFiltersPersistToSettings(t *testing.T) {
	app, fe := bootApp(t)

	// t → PUT
	m, _ := app.Update(key('t'))
	app = m.(App)
	m, _ = app.Update(down()) // 全部 → CALL
	app = m.(App)
	m, _ = app.Update(down()) // CALL → PUT
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	if app.sideFilter != 'P' {
		t.Fatalf("方向筛选应为 PUT，实际 %q", app.sideFilter)
	}
	if fe.settings.SideFilter != "P" {
		t.Fatalf("settings.SideFilter 应落盘为 P，实际 %q", fe.settings.SideFilter)
	}

	// b → U本位
	m, _ = app.Update(key('b'))
	app = m.(App)
	m, _ = app.Update(down()) // 全部 → 币本位
	app = m.(App)
	m, _ = app.Update(down()) // 币本位 → U本位
	app = m.(App)
	m, _ = app.Update(enter())
	app = m.(App)
	if app.settleFilter != 'U' {
		t.Fatalf("本位筛选应为 U，实际 %q", app.settleFilter)
	}
	if fe.settings.SettleFilter != "U" {
		t.Fatalf("settings.SettleFilter 应落盘为 U，实际 %q", fe.settings.SettleFilter)
	}

	// 重启（同一 fakeExec 持有 settings）→ 筛选恢复。
	app2 := New(fakeFetcher{snap: buildTestSnap()}, fe, "BTC-USDT")
	if app2.sideFilter != 'P' || app2.settleFilter != 'U' {
		t.Fatalf("重启后应恢复 P/U 筛选，实际 %q/%q", app2.sideFilter, app2.settleFilter)
	}

	// Esc 清除并同步落盘。
	m, _ = app.Update(esc())
	app = m.(App)
	if app.sideFilter != 0 || app.settleFilter != 0 {
		t.Fatalf("Esc 后筛选应清空，实际 %q/%q", app.sideFilter, app.settleFilter)
	}
	if fe.settings.SideFilter != "" || fe.settings.SettleFilter != "" {
		t.Fatalf("清除后 settings 应为空，实际 %q/%q", fe.settings.SideFilter, fe.settings.SettleFilter)
	}
}

// 每行单元格数必须与表头列数一致（新增/删除列时防止错位）。
func TestTUIRowsMatchColumns(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 132, Height: 40})
	app = m.(App)
	snap := buildTestSnap()
	snap.OptionRows = []strategy.OptionRow{
		{InstID: "BTC-USD-261106-80000-C", OptType: 'C', OptAPR: 0.5, APRValid: true,
			BidPx: "0.02", Strike: 80000, SpotPx: 79500, Days: 10},
	}
	m, _ = app.Update(snapMsg{snap: snap})
	app = m.(App)
	check := func(page string) {
		cols := len(app.table.Columns())
		rows := app.table.Rows()
		if len(rows) == 0 {
			t.Fatalf("%s 应渲染表格行", page)
		}
		for i, r := range rows {
			if len(r) != cols {
				t.Fatalf("%s 第 %d 行列数 %d ≠ 表头列数 %d", page, i, len(r), cols)
			}
		}
	}
	check("决策页")
	m, _ = app.Update(key('2'))
	app = m.(App)
	check("期权链页")
}

// 不可对齐的行也允许手动申购 DCY（与 Web 一致）。
func TestTUIUnalignedRowAllowsManualDCD(t *testing.T) {
	app, _ := bootApp(t)
	snap := buildTestSnap()
	snap.Decisions[1].Action = strategy.ActionUnaligned
	snap.Decisions[1].ReasonCode = "no_exact_contract"
	m, _ := app.Update(snapMsg{snap: snap})
	app = m.(App)
	m, _ = app.Update(down())
	app = m.(App)
	m, _ = app.Update(key('d'))
	app = m.(App)
	if !app.inputMode || app.draft == nil || app.draft.kind != "dcd" {
		t.Fatalf("不可对齐行应打开 DCY 数量输入: input=%v draft=%+v", app.inputMode, app.draft)
	}
	if !strings.Contains(app.draft.label, "未对齐") {
		t.Fatalf("手动申购应标注未对齐: %q", app.draft.label)
	}
}

func TestTUIManualSkipsStrategyForRejectedRow(t *testing.T) {
	app, _ := bootApp(t)
	snap := buildTestSnap()
	// 策略拒绝（yield_too_low）不阻止手动申购 / 卖出；只要有产品/买盘即可。
	snap.Decisions[1].Action = strategy.ActionNone
	snap.Decisions[1].ReasonCode = strategy.ReasonYieldTooLow
	snap.Decisions[1].Row.OptMatched = true
	snap.Decisions[1].Row.OptBidPx = "1200"
	snap.Decisions[1].Row.OptInstID = "BTC-USD-261113-80000-P"
	m, _ := app.Update(snapMsg{snap: snap})
	app = m.(App)
	m, _ = app.Update(down())
	app = m.(App)

	m, _ = app.Update(key('d'))
	app = m.(App)
	if !app.inputMode || app.draft == nil || app.draft.kind != "dcd" {
		t.Fatalf("策略拒绝后仍应允许手动申购: input=%v draft=%+v", app.inputMode, app.draft)
	}
	if !strings.Contains(app.draft.label, "跳过策略") {
		t.Fatalf("手动申购应标注跳过策略: %q", app.draft.label)
	}
	m, _ = app.Update(esc())
	app = m.(App)

	m, _ = app.Update(key('o'))
	app = m.(App)
	if !app.inputMode || app.draft == nil || app.draft.kind != "option" {
		t.Fatalf("策略拒绝后仍应允许手动卖出有买盘的期权: input=%v draft=%+v", app.inputMode, app.draft)
	}
	if !strings.Contains(app.draft.label, "跳过策略") {
		t.Fatalf("手动卖出应标注跳过策略: %q", app.draft.label)
	}
}

func TestTUIOptionChainManualSell(t *testing.T) {
	app, _ := bootApp(t)
	snap := buildTestSnap()
	snap.OptionRows = []strategy.OptionRow{{
		InstID: "BTC-USD-261106-80000-C", OptType: 'C', Strike: 80000,
		Expiry: time.Now().Add(10 * 24 * time.Hour), Days: 10,
		BidPx: "1200", APRValid: true, OptAPR: 0.5, SettleCcy: "BTC", SpotPx: 79500,
		CtVal: 0.01, CtValCcy: "BTC",
	}}
	m, _ := app.Update(snapMsg{snap: snap})
	app = m.(App)
	m, _ = app.Update(key('2'))
	app = m.(App)
	m, _ = app.Update(key('o'))
	app = m.(App)
	if !app.inputMode || app.draft == nil || app.draft.kind != "option" {
		t.Fatalf("期权链有买盘的行应允许手动卖出: input=%v draft=%+v", app.inputMode, app.draft)
	}
	if app.draft.instID != "BTC-USD-261106-80000-C" {
		t.Fatalf("手动卖出合约不符: %+v", app.draft)
	}
	if hint := app.inputHint(); !strings.Contains(hint, "1 张 = 0.01 BTC") {
		t.Fatalf("手动卖出应标注每张金额: %q", hint)
	}
}

// 期权手动下单必须标注「每张多少钱」：名义敞口 + 单张权利金。
func TestTUIOptionPerContractText(t *testing.T) {
	app, _ := bootApp(t)
	d := &orderDraft{kind: "option", ctVal: 0.01, bid: 0.0012, settle: "BTC", base: "BTC"}
	got := app.optionUnitText(d)
	if !strings.Contains(got, "1 张 = 0.01 BTC ≈ 795.00 USDT") {
		t.Fatalf("缺少单张名义: %q", got)
	}
	if !strings.Contains(got, "卖 1 张约收 0.95 USDT") {
		t.Fatalf("缺少单张权利金: %q", got)
	}
	d.ctVal = 0
	if got := app.optionUnitText(d); !strings.Contains(got, "每张金额未知") {
		t.Fatalf("缺乘数时应明确提示: %q", got)
	}
}

func TestToStrikeCell(t *testing.T) {
	cases := []struct {
		name   string
		typ    rune
		strike float64
		spot   float64
		want   string
	}{
		{"PUT 需跌", 'P', 70000, 76000, "需跌 7.89%"},
		{"PUT 已穿", 'P', 77000, 76770, "已穿过行权 0.30%"},
		{"CALL 需涨", 'C', 80000, 76000, "需涨 5.26%"},
		{"CALL 已穿", 'C', 75000, 76000, "已穿过行权 1.32%"},
	}
	for _, c := range cases {
		if got := toStrikeCell(c.typ, c.strike, c.spot); got != c.want {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// 下单失败必须用醒目面板显示「订单 / 原因 / 建议」，而不是只甩到底部一行。
func TestTUIOrderFailurePanel(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 80, Height: 40})
	app = m.(App)
	m, _ = app.Update(orderResultMsg{
		kind: "option", key: "opt|BTC-USD-261106-80000-C", auto: false,
		label: "卖出 CALL BTC-USD-261106-80000-C 1 张",
		err:   errors.New("okx: 51008 账户余额不足"),
	})
	app = m.(App)
	if app.orderFeedback == nil {
		t.Fatal("手动下单失败应弹出结果面板")
	}
	view := app.View()
	for _, want := range []string{"下单失败", "卖出 CALL BTC-USD-261106-80000-C", "账户余额不足", "建议：", "x 关闭"} {
		if !strings.Contains(view, want) {
			t.Fatalf("错误面板缺少 %q:\n%s", want, view)
		}
	}
	// 面板按 80 列渲染，不能把表格/边框撑破。
	panel := app.orderFeedbackView()
	for _, line := range strings.Split(panel, "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("面板行宽 %d > 80: %q", w, line)
		}
	}
	// 切到 Settings 页后面板仍在，且 x 仍可关闭（提示里的「按 5 调上限」场景）。
	m, _ = app.Update(key('5'))
	app = m.(App)
	if app.orderFeedback == nil {
		t.Fatal("切页后面板应保留")
	}
	m, _ = app.Update(key('x'))
	app = m.(App)
	if app.orderFeedback != nil || strings.Contains(app.View(), "下单失败") {
		t.Fatal("x 应关闭下单结果面板")
	}
}

// 结果未知（可能已成交）优先级最高：自动单也要弹面板，并提示先对账。
func TestTUIOrderAmbiguousPanel(t *testing.T) {
	app, fe := bootApp(t)
	app.autoOn = true
	err := &okx.AmbiguousError{Op: "option_order", Err: errors.New("timeout")}
	m, cmd := app.Update(orderResultMsg{
		kind: "option", key: "opt|BTC-USD-261106-80000-C", auto: true,
		label: "卖出 CALL BTC-USD-261106-80000-C 1 张", err: err,
	})
	app = m.(App)
	if cmd != nil {
		runCmd(t, cmd)
	}
	if app.orderFeedback == nil || !app.orderFeedback.ambiguous {
		t.Fatalf("结果未知应弹面板: %+v", app.orderFeedback)
	}
	if body := app.View(); !strings.Contains(body, "结果未知") || !strings.Contains(body, "不要重复下单") {
		t.Fatalf("缺少对账提示:\n%s", body)
	}
	if len(fe.autoFailRows) != 1 {
		t.Fatalf("自动失败记录应落盘: %d", len(fe.autoFailRows))
	}
}

// 自动单的普通行情失败不弹大红框（避免每分钟刷屏），仍写入 autoNote/失败记录。
func TestTUIAutoFailureStaysCompact(t *testing.T) {
	app, fe := bootApp(t)
	app.autoOn = true
	app.orderFeedback = nil
	m, cmd := app.Update(orderResultMsg{
		kind: "option", key: "opt|BTC-USD-261106-80000-C", auto: true,
		label: "卖出 CALL BTC-USD-261106-80000-C 1 张",
		err:   errors.New("行情变动：当前卖方 APR 低于要求"),
	})
	app = m.(App)
	if cmd != nil {
		runCmd(t, cmd)
	}
	if app.orderFeedback != nil {
		t.Fatalf("自动普通失败不应弹面板: %+v", app.orderFeedback)
	}
	if !app.flashIsErr || len(fe.autoFailRows) != 1 {
		t.Fatalf("自动失败仍应显示 flash 并落盘: flash=%q rows=%d", app.flash, len(fe.autoFailRows))
	}
}

// 数量校验错误显示在输入框下方，且开始改数字后自动消失。
func TestTUIOrderInputErrorInline(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 80, Height: 40})
	app = m.(App)
	m, _ = app.Update(key('o'))
	app = m.(App)
	if !app.inputMode {
		t.Fatal("o 应进入数量输入")
	}
	app.input.SetValue("0")
	m, _ = app.Update(enter())
	app = m.(App)
	if !app.inputMode || !app.flashIsErr {
		t.Fatalf("数量 0 应留在输入层并报错: input=%v flash=%q", app.inputMode, app.flash)
	}
	if panel := app.orderPanel(); !strings.Contains(panel, "数量需为正数") {
		t.Fatalf("输入框下应显示错误:\n%s", panel)
	}
	// 输入一个数字后旧错误清除。
	m, _ = app.Update(key('1'))
	app = m.(App)
	if app.flashIsErr || strings.Contains(app.orderPanel(), "数量需为正数") {
		t.Fatalf("修改数量后旧错误应清除: flash=%q", app.flash)
	}
}

// 手动单成功但触发风控「只提示不拦截」：保留黄色面板，避免提示一闪而过。
func TestTUIOrderWarningPanel(t *testing.T) {
	app, _ := bootApp(t)
	m, _ := app.Update(tea.WindowSizeMsg{Width: 90, Height: 40})
	app = m.(App)
	m, _ = app.Update(orderResultMsg{
		kind: "option", key: "opt|BTC-USD-261106-80000-C",
		label: "卖出 CALL BTC-USD-261106-80000-C 2 张",
		out: executor.Outcome{
			Detail:   "已提交（sim-local）",
			Warnings: []string{"单笔 1520 USDT 超过上限 1200，已放行（仅提示）"},
		},
	})
	app = m.(App)
	if app.orderFeedback == nil || app.orderFeedback.err != "" {
		t.Fatalf("带提示的成功应生成结果面板: %+v", app.orderFeedback)
	}
	body := app.View()
	for _, want := range []string{"已提交 · 有提示", "已提交（sim-local）", "超过上限", "x 关闭"} {
		if !strings.Contains(body, want) {
			t.Fatalf("提示面板缺少 %q:\n%s", want, body)
		}
	}
}

// DCY 拉取失败时，空状态必须显示真实原因（如 50105 Passphrase），
// 而不是笼统地让用户「需要 API Key」。
func TestTUIEmptyHintShowsDCYError(t *testing.T) {
	app, _ := bootApp(t)
	app.snap.DCYAvailable = false
	app.snap.Warn = "双币赢不可用（需实盘 API Key；模拟盘无金融产品）→ [双币赢产品(C): okx api error: code=50105 msg=Request header OK-ACCESS-PASSPHRASE incorrect. → Passphrase 不正确]"
	app.settings.APIKey = "configured-key"
	hint := app.emptyHint()
	for _, want := range []string{"DCY 不可用", "50105", "Passphrase 不正确"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("空状态缺少 %q:\n%s", want, hint)
		}
	}
	// 有明确错误时不应再显示误导性的「未配置 Key」。
	if strings.Contains(hint, "未配置实盘 API Key") {
		t.Fatalf("已配置 Key 时仍提示未配置:\n%s", hint)
	}
}
