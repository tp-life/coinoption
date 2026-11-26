package executor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tp/coinoption/internal/okx"
	"github.com/tp/coinoption/internal/store"
)

func riskTestProduct(now time.Time, strike, absYield float64) okx.DCDProduct {
	return okx.DCDProduct{
		ProductID: "BTC-USDT-TEST-P", BaseCcy: "BTC", QuoteCcy: "USDT",
		NotionalCcy: "USDT", OptType: "P", Uly: "BTC-USD",
		Strike: okx.FlexReal(strike), AbsYield: okx.FlexReal(absYield),
		MinSize: okx.FlexReal(10), MaxSize: okx.FlexReal(100000), StepSz: okx.FlexReal(1),
		ExpTime: okx.FlexInt(now.Add(22 * 24 * time.Hour).UnixMilli()),
	}
}

func riskTestExecutor(t *testing.T, lim Limits) *Executor {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return New(ModeSimLocal, nil, NewGuard(lim), st,
		func(string) (float64, error) { return 100000, nil })
}

// v2：组合累计 Delta 超限时，第二笔必须被拒（此前只按单笔折算，永远不生效）。
func TestSubmitDCDDeltaCapRejectsSecond(t *testing.T) {
	lim := DefaultLimits()
	lim.TotalExposureUSDT = 1000
	lim.PerOrderUSDT = 100
	lim.MaxConcurrent = 5
	lim.DCDDeltaExposureUSDT = 50
	lim.StressLossPct = 0 // 本用例只验证 Delta 门槛
	e := riskTestExecutor(t, lim)

	p := riskTestProduct(time.Now(), 97000, 0.02) // 约 3% OTM，delta ≈ 0.35-0.45
	if _, err := e.SubmitDCD(p, 100); err != nil {
		t.Fatalf("第一笔应通过: %v", err)
	}
	_, err := e.SubmitDCD(p, 100)
	if err == nil {
		t.Fatal("第二笔应被累计 Delta 拒绝")
	}
	var le *LimitError
	if !errors.As(err, &le) || le.Field != "delta_exposure" {
		t.Fatalf("期望 delta_exposure，实际 %v", err)
	}
}

// v2：−30% 压力情景浮亏超限时拒绝新单（含已有在持）。
func TestSubmitDCDStressCapRejectsSecond(t *testing.T) {
	lim := DefaultLimits()
	lim.TotalExposureUSDT = 1000
	lim.PerOrderUSDT = 100
	lim.MaxConcurrent = 5
	lim.DCDDeltaExposureUSDT = 0 // 关闭 Delta，只看压力
	lim.StressShockPct = 0.30
	lim.StressLossPct = 0.05 // 50 USDT
	e := riskTestExecutor(t, lim)

	// K=95% spot：单笔 −30% 浮亏 = 100×(1−70/95) ≈ 26.3；两笔 52.6 > 50。
	p := riskTestProduct(time.Now(), 95000, 0.02)
	if _, err := e.SubmitDCD(p, 100); err != nil {
		t.Fatalf("第一笔应通过: %v", err)
	}
	_, err := e.SubmitDCD(p, 100)
	if err == nil {
		t.Fatal("第二笔应被压力情景拒绝")
	}
	var le *LimitError
	if !errors.As(err, &le) || le.Field != "stress_loss" {
		t.Fatalf("期望 stress_loss，实际 %v", err)
	}
}

// Delta 估计：合理输入应落在 (0,1)，非法输入按 0/0.5 处理而不是 NaN。
func TestDCDDeltaSanity(t *testing.T) {
	now := time.Now()
	pos := dcdRiskPos{Strike: 95000, AbsYield: 0.02, ExpTime: now.Add(22 * 24 * time.Hour)}
	if d := dcdDelta(pos, 100000, now); d < 0.05 || d > 1 {
		t.Fatalf("delta = %v，期望 (0.05,1)", d)
	}
	pos.AbsYield = 0
	if d := dcdDelta(pos, 100000, now); d != 0 {
		t.Fatalf("无报价应返回 0，实际 %v", d)
	}
	pos.AbsYield = 0.02
	pos.ExpTime = now.Add(-time.Hour)
	if d := dcdDelta(pos, 100000, now); d != 0 {
		t.Fatalf("已到期应返回 0，实际 %v", d)
	}
}

// 手动下单（Advisory）：单笔/总敞口/并发/日笔数越限只提示，仍然成交并占用额度；
// 自动路径（SubmitDCD）继续硬拒绝。
func TestSubmitDCDAdvisoryBypassesLimits(t *testing.T) {
	lim := DefaultLimits()
	lim.TotalExposureUSDT = 50
	lim.PerOrderUSDT = 50
	lim.MaxConcurrent = 1
	lim.MaxSessionsPerDay = 1
	lim.DCDDeltaExposureUSDT = 0
	lim.StressLossPct = 0
	e := riskTestExecutor(t, lim)
	p := riskTestProduct(time.Now(), 90000, 0.02)

	if _, err := e.SubmitDCD(p, 100); err == nil {
		t.Fatal("自动路径应被单笔上限拒绝")
	}

	out, err := e.SubmitDCDAdvisory(p, 100)
	if err != nil {
		t.Fatalf("手动路径应放行: %v", err)
	}
	if len(out.Warnings) == 0 {
		t.Fatal("越限应产生提示")
	}
	joined := strings.Join(out.Warnings, "；")
	for _, want := range []string{"单笔", "总敞口"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("提示应包含 %q，实际 %q", want, joined)
		}
	}

	out2, err := e.SubmitDCDAdvisory(p, 100)
	if err != nil {
		t.Fatalf("第二笔手动单也应放行: %v", err)
	}
	joined = strings.Join(out2.Warnings, "；")
	for _, want := range []string{"并发上限", "日笔数上限"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("第二笔提示应包含 %q，实际 %q", want, joined)
		}
	}
	g := e.State()
	if g.OpenCount != 2 || g.ExposureUSDT < 200-1e-9 {
		t.Fatalf("手动放行仍须占用额度: %+v", g)
	}
}

// 手动下单：组合累计 Delta 超限也只提示，不拦单。
func TestSubmitDCDAdvisoryRiskCapsWarn(t *testing.T) {
	lim := DefaultLimits()
	lim.TotalExposureUSDT = 1000
	lim.PerOrderUSDT = 100
	lim.MaxConcurrent = 5
	lim.DCDDeltaExposureUSDT = 50
	lim.StressLossPct = 0
	e := riskTestExecutor(t, lim)
	p := riskTestProduct(time.Now(), 97000, 0.02)

	if _, err := e.SubmitDCD(p, 100); err != nil {
		t.Fatalf("第一笔应通过: %v", err)
	}
	out, err := e.SubmitDCDAdvisory(p, 100)
	if err != nil {
		t.Fatalf("手动放行失败: %v", err)
	}
	if !strings.Contains(strings.Join(out.Warnings, "；"), "delta_exposure") {
		t.Fatalf("应提示累计 Delta 超限，实际 %v", out.Warnings)
	}
}

// 回归：live 模式的组合风控不能把历史 sim_orders.jsonl 纸面单计入在持。
func TestLiveRiskIgnoresSimPaperOrders(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.SaveSim(store.SimOrder{
		ID: "sim-old", Kind: "dcd", Mode: string(ModeSimLocal),
		ProductID: "BTC-USDT-OLD-P", OptType: 'P', Strike: 97000,
		AbsYield: 0.02, Amt: 500, InvestCcy: "USDT", AmtUSDT: 500,
		ExpTime: now.Add(20 * 24 * time.Hour), CreatedAt: now, State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.DCDDeltaExposureUSDT = 50
	e := New(ModeLive, nil, NewGuard(lim), st, func(string) (float64, error) { return 100000, nil })
	pos, err := e.openDCDPositions("BTC")
	if err != nil {
		t.Fatalf("openDCDPositions: %v", err)
	}
	if len(pos) != 0 {
		t.Fatalf("live 模式不应加载纸面单，实际 %+v", pos)
	}
}

// 回归：StressMaxLossUSDT 与 TotalExposureUSDT 解耦时必须按策略资金上限拦截。
func TestStressCapDecoupledFromTotalExposure(t *testing.T) {
	lim := DefaultLimits()
	lim.TotalExposureUSDT = 5000 // 账户已有大额在持
	lim.PerOrderUSDT = 500
	lim.DCDDeltaExposureUSDT = 0
	lim.StressShockPct = 0.30
	lim.StressLossPct = 0.10
	lim.StressMaxLossUSDT = 50 // 策略资金 500 × 10%
	e := riskTestExecutor(t, lim)

	// K=95k, spot=100k → 单笔 200 USDT 在 -30% 下亏 200×(1-70/95)=52.6 > 50
	p := riskTestProduct(time.Now(), 95000, 0.02)
	_, err := e.SubmitDCD(p, 200)
	var le *LimitError
	if !errors.As(err, &le) || le.Field != "stress_loss" {
		t.Fatalf("应按 StressMaxLossUSDT=50 拒绝，实际 %v", err)
	}
}

// 回归：现货跌破老仓行权价（实值）时 |delta| 必须大于 0.5（趋近 1.0），不能按 0.5 低估；
// 同时 CALL 产品不套用 PUT 压力/Delta 风控。
func TestDCDRiskITMDeltaAndCallBypass(t *testing.T) {
	now := time.Now()
	itm := dcdRiskPos{Strike: 95000, AbsYield: 0.015, ExpTime: now.Add(15 * 24 * time.Hour)}
	if d := dcdDeltaWithRef(itm, 80000, now, 0.55); d <= 0.70 {
		t.Fatalf("深度实值 PUT |delta| 应远高于 0.5，实际 %.4f", d)
	}

	lim := DefaultLimits()
	lim.TotalExposureUSDT = 1000
	lim.PerOrderUSDT = 500
	lim.DCDDeltaExposureUSDT = 10
	lim.StressMaxLossUSDT = 10
	e := riskTestExecutor(t, lim)
	callProd := riskTestProduct(now, 120000, 0.02)
	callProd.OptType = "C"
	callProd.NotionalCcy = "BTC"
	callProd.MinSize = okx.FlexReal(0.001)
	callProd.StepSz = okx.FlexReal(0.001)
	if err := e.checkDCDRisk(callProd, 100); err != nil {
		t.Fatalf("CALL 产品不应触发 PUT 组合风控: %v", err)
	}
}
