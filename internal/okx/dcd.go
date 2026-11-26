package okx

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ─── 双币赢（DCD, Dual Currency Deposit）── 官方分节：金融产品/双币赢 ───
// 全部端点限速规则为 User ID，需要签名（M0 实测确认权限要求）。

const (
	pathDCDCurrencyPairs = "/api/v5/finance/sfp/dcd/currency-pair"
	pathDCDProducts      = "/api/v5/finance/sfp/dcd/products"
	pathDCDQuote         = "/api/v5/finance/sfp/dcd/quote"         // 10次/60s
	pathDCDTrade         = "/api/v5/finance/sfp/dcd/trade"         // 2次/60s
	pathDCDRedeemQuote   = "/api/v5/finance/sfp/dcd/redeem-quote"  // 10次/60s
	pathDCDRedeem        = "/api/v5/finance/sfp/dcd/redeem"        // 2次/60s
	pathDCDOrderStatus   = "/api/v5/finance/sfp/dcd/order-status"  // 3次/s
	pathDCDOrderHistory  = "/api/v5/finance/sfp/dcd/order-history" // 1次/s
)

// DCDResult 统一简单回执结构（quote/trade/redeem 均为 data[0] 对象）。
type DCDResult struct {
	OrdID string `json:"ordId"`
	State string `json:"state"`
	SCode string `json:"sCode"`
	SMsg  string `json:"sMsg"`
}

// DCDCurrencyPair 可用币对。
type DCDCurrencyPair struct {
	BaseCcy  string `json:"baseCcy"`
	QuoteCcy string `json:"quoteCcy"`
	OptType  string `json:"optType"` // C | P
	Uly      string `json:"uly"`     // BTC-USD（指数底用，与期权最小单位一致）
}

// DCDProduct 在售产品。
// 字段语义（官方文档核对）：
//   - absYield     绝对收益率（小数，如 0.00232413）
//   - annualizedYield 年化收益率（decimal 小数，如 0.0541 = 5.41%）
//   - notionalCcy  投资币种：optType=C → baseCcy（币本位高卖）；optType=P → quoteCcy（USDT 低买）
//   - uly          与期权的底层指数一致（BTC-USD），可直接对齐期权链
type DCDProduct struct {
	ProductID           string   `json:"productId"` // BTC-USDT-260327-54500-P
	BaseCcy             string   `json:"baseCcy"`
	QuoteCcy            string   `json:"quoteCcy"`
	NotionalCcy         string   `json:"notionalCcy"`
	OptType             string   `json:"optType"` // C=看涨(高卖) | P=看跌(低买)
	Uly                 string   `json:"uly"`     // BTC-USD
	Strike              flexReal `json:"strike"`
	AbsYield            flexReal `json:"absYield"`
	AnnualizedYield     flexReal `json:"annualizedYield"`
	MinSize             flexReal `json:"minSize"`
	MaxSize             flexReal `json:"maxSize"`
	StepSz              flexReal `json:"stepSz"`
	ListTime            flexInt  `json:"listTime"`            // ms
	ExpTime             flexInt  `json:"expTime"`             // 到期 ms
	InterestAccrualTime flexInt  `json:"interestAccrualTime"` // 计息开始 ms
	RedeemStartTime     flexInt  `json:"redeemStartTime"`     // 提前赎回开始 ms
	RedeemEndTime       flexInt  `json:"redeemEndTime"`
	TradeEndTime        flexInt  `json:"tradeEndTime"` // 申购截止 ms
	QuoteTime           flexInt  `json:"quoteTime"`    // 报价生成 ms
}

// DCDQuoteRequest 报价请求。
type DCDQuoteRequest struct {
	ProductID   string  `json:"productId"`
	NotionalSz  float64 `json:"notionalSz"`
	NotionalCcy string  `json:"notionalCcy"`
}

// MarshalJSON 把 NotionalSz 始终格式化为非科学计数法的十进制字符串
// （默认 float64 ",string" 在 <1e-4 时会输出 "5e-05"，会被 OKX 拒绝）。
func (r DCDQuoteRequest) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ProductID   string `json:"productId"`
		NotionalSz  string `json:"notionalSz"`
		NotionalCcy string `json:"notionalCcy"`
	}{
		ProductID:   r.ProductID,
		NotionalSz:  strconv.FormatFloat(r.NotionalSz, 'f', -1, 64),
		NotionalCcy: r.NotionalCcy,
	})
}

// flexText 兼容字符串与裸数字的文本字段（OKX 金融接口部分数值字段形态不统一）。
type flexText string

func (s *flexText) UnmarshalJSON(b []byte) error {
	raw := strings.TrimSpace(string(b))
	if raw == "" || raw == "null" {
		*s = ""
		return nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = flexText(v)
		return nil
	}
	*s = flexText(raw)
	return nil
}

// DCDQuote 报价响应（quoteId 有效期内才能下单）。
type DCDQuote struct {
	QuoteID             string   `json:"quoteId"`
	ProductID           string   `json:"productId"`
	AbsYield            flexReal `json:"absYield"`
	AnnualizedYield     flexReal `json:"annualizedYield"`
	NotionalSz          flexText `json:"notionalSz"`
	NotionalCcy         string   `json:"notionalCcy"`
	InterestAccrualTime flexInt  `json:"interestAccrualTime"`
	ValidUntil          flexInt  `json:"validUntil"`
	IdxPx               flexText `json:"idxPx"`
}

// GetDCDCurrencyPairs 可用币对。
func (c *Client) GetDCDCurrencyPairs() ([]DCDCurrencyPair, error) {
	raw, err := c.get(ctx(), pathDCDCurrencyPairs, nil)
	return wrapKeys[DCDCurrencyPair](raw, err, "currencyPairs", "pairs", "data")
}

// GetDCDProducts 在售产品（baseCcy/quoteCcy/optType 均必填）。
// 限速 1次/s，注意调用方自带节流。
func (c *Client) GetDCDProducts(baseCcy, quoteCcy, optType string) ([]DCDProduct, error) {
	q := url.Values{
		"baseCcy":  {baseCcy},
		"quoteCcy": {quoteCcy},
		"optType":  {optType},
	}
	raw, err := c.get(ctx(), pathDCDProducts, q)
	return wrapKeys[DCDProduct](raw, err, "products", "list")
}

// PostDCDQuote 阶段一：请求实时报价（quoteId 有有效期）。
func (c *Client) PostDCDQuote(req DCDQuoteRequest) ([]DCDQuote, error) {
	// 报价无副作用，可按幂等请求重试（5xx/超时重发不会造成重复申购）。
	q, err := c.postDecodeIdem[DCDQuote](pathDCDQuote, req)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return nil, errNoData
	}
	return []DCDQuote{*q}, nil
}

// PostDCDTrade 阶段二：用有效 quoteId 下单。
func (c *Client) PostDCDTrade(quoteID string) ([]DCDResult, error) {
	body := map[string]string{"quoteId": quoteID}
	r, err := c.postDecode[DCDResult](pathDCDTrade, body)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errNoData
	}
	if r.SCode != "" && r.SCode != "0" {
		return nil, fmt.Errorf("双币赢下单被拒 sCode=%s sMsg=%s", r.SCode, r.SMsg)
	}
	return []DCDResult{*r}, nil
}

// GetDCDOrderStatus 订单实时状态。
func (c *Client) GetDCDOrderStatus(ordID string) ([]DCDResult, error) {
	q := url.Values{"ordId": {ordID}}
	return wrap[DCDResult](c.get(ctx(), pathDCDOrderStatus, q))
}

// GetDCDOrderHistory 历史订单（state 可空）。
func (c *Client) GetDCDOrderHistory(ordID, productID, uly, state string, limit int) ([]DCDOrder, error) {
	q := url.Values{}
	if ordID != "" {
		q.Set("ordId", ordID)
	}
	if productID != "" {
		q.Set("productId", productID)
	}
	if uly != "" {
		q.Set("uly", uly)
	}
	if state != "" {
		q.Set("state", state)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	raw, err := c.get(ctx(), pathDCDOrderHistory, q)
	return wrapKeys[DCDOrder](raw, err, "orders", "list")
}

// DCDOrder 历史订单（持仓页/结算重放用）。
type DCDOrder struct {
	OrdID           string `json:"ordId"`
	QuoteID         string `json:"quoteId"`
	State           string `json:"state"`
	ProductID       string `json:"productId"`
	BaseCcy         string `json:"baseCcy"`
	QuoteCcy        string `json:"quoteCcy"`
	Uly             string `json:"uly"`
	Strike          string `json:"strike"`
	NotionalSz      string `json:"notionalSz"`
	NotionalCcy     string `json:"notionalCcy"`
	AbsYield        string `json:"absYield"`
	AnnualizedYield string `json:"annualizedYield"`
	YieldSz         string `json:"yieldSz"`
	YieldCcy        string `json:"yieldCcy"`
	SettleSz        string `json:"settleSz"`
	SettleCcy       string `json:"settleCcy"`
	SettlePx        string `json:"settlePx"`
	ExpTime         flexInt `json:"expTime"`
	CTime           flexInt `json:"cTime"`
	UTime           flexInt `json:"uTime"`
	// 提前赎回窗口（毫秒）；0 = 该产品/币对不支持提前赎回（BTC/ETH 币对）。
	RedeemStartTime flexInt `json:"redeemStartTime"`
	RedeemEndTime   flexInt `json:"redeemEndTime"`
	SettleTime      flexInt `json:"settleTime"`
}

// DCDRedeemQuote 提前赎回报价（redeem-quote）。
//
// 赎回只能拿回**申购币种**，金额可能低于本金（亏损），下单前必须展示。
// 费率/金额按平台返回为准；ValidUntil 为毫秒时间戳。
type DCDRedeemQuote struct {
	OrdID      string   `json:"ordId"`
	QuoteID    string   `json:"quoteId"`
	RedeemCcy  string   `json:"redeemCcy"`
	RedeemSz   flexReal `json:"redeemSz"`
	TermRate   flexReal `json:"termRate"`
	ValidUntil flexInt  `json:"validUntil"`
}

// PostDCDRedeemQuote 申请提前赎回报价（10次/60s，无副作用，可安全重试）。
func (c *Client) PostDCDRedeemQuote(ordID string) (*DCDRedeemQuote, error) {
	body := map[string]string{"ordId": ordID}
	q, err := c.postDecodeIdem[DCDRedeemQuote](pathDCDRedeemQuote, body)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return nil, errNoData
	}
	return q, nil
}

// PostDCDRedeem 确认提前赎回（2次/60s，写操作：不重试，结果不明返回
// *AmbiguousError，调用方必须查订单状态而不是重发）。
func (c *Client) PostDCDRedeem(ordID, quoteID string) ([]DCDResult, error) {
	body := map[string]string{"ordId": ordID, "quoteId": quoteID}
	r, err := c.postDecode[DCDResult](pathDCDRedeem, body)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errNoData
	}
	if r.SCode != "" && r.SCode != "0" {
		return nil, fmt.Errorf("双币赢提前赎回被拒 sCode=%s sMsg=%s", r.SCode, r.SMsg)
	}
	return []DCDResult{*r}, nil
}
