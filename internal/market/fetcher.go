package market

import (
	"context"
	"sync"
	"time"

	"github.com/tp/coinoption/internal/okx"
	"github.com/tp/coinoption/internal/strategy"
)

// Fetcher main → ui 的适配器。
//
// 参数（阈值/期限/资金）可运行时调整：Settings 页改完立即生效，
// 下一次刷新即用新参数重算决策。锁保护并发刷新与参数写入。
//
// UseWS=true 时使用 market.Live（OKX WebSocket 实时行情）；
// false 时保持旧行为：REST 拉取 + 15s 本地缓存。
type Fetcher struct {
	C     *okx.Client
	UseWS bool
	// IVHist 可选的 IV 历史采样器（分位）；启动时注入，运行期只读。
	IVHist *IVHistory

	mu           sync.Mutex
	p            strategy.Params
	lives        map[string]*liveHandle
	liveRetry    map[string]time.Time
	liveStarting map[string]chan struct{} // 非 nil = 该标的 WS bootstrap 在途（避免持锁做网络 I/O）
	rest         map[string]restEntry

	restMu sync.Mutex
}

// maxLiveUnderlyings 允许同时保持的实时 WS 标的数量上限（BTC/ETH/SOL 等），
// 防止自动交易盯 BTC 时用户在 Web 切看 ETH/SOL 导致每秒反复断连重建 WS。
const maxLiveUnderlyings = 4

type liveHandle struct {
	live     *Live
	cancel   context.CancelFunc
	lastUsed time.Time
}

type restEntry struct {
	snap *Snapshot
	at   time.Time
}

func (f *Fetcher) params() strategy.Params {
	f.mu.Lock()
	p := f.p
	f.mu.Unlock()
	if p.MinOptionEdge == 0 && p.DaysMax == 0 {
		return strategy.DefaultParams()
	}
	return p
}

// FetchSnapshot 实现 ui.Fetcher / web.SnapshotFetcher。
func (f *Fetcher) FetchSnapshot(uly string) (*Snapshot, error) {
	p := f.params()
	if f.UseWS {
		return f.liveSnapshot(uly, p)
	}
	return f.restSnapshot(uly, p)
}

func (f *Fetcher) liveSnapshot(uly string, p strategy.Params) (*Snapshot, error) {
	f.mu.Lock()
	if h := f.lives[uly]; h != nil {
		h.lastUsed = time.Now()
		l := h.live
		f.mu.Unlock()
		return l.Snapshot(), nil
	}
	// 已有该标的 bootstrap 在途：等它结束再重新判断，避免并发建两条 WS。
	// 关键点是**不持锁做网络 I/O**——否则 SetParams/Close 会被 WS 握手卡住，
	// 设置页保存、退出 TUI 都会跟着挂起。
	if wait := f.liveStarting[uly]; wait != nil {
		f.mu.Unlock()
		<-wait
		return f.liveSnapshot(uly, p)
	}
	// 刚失败过就先用 REST 兜底一小段时间，避免每次刷新都卡在 WS 初始化。
	if until, ok := f.liveRetry[uly]; ok && time.Now().Before(until) {
		f.mu.Unlock()
		return f.restSnapshot(uly, p)
	}
	if f.liveStarting == nil {
		f.liveStarting = make(map[string]chan struct{}, 4)
	}
	wait := make(chan struct{})
	f.liveStarting[uly] = wait
	f.mu.Unlock()

	l := NewLive(f.C, uly, p)
	l.SetIVHistory(f.IVHist)
	ctx, cancel := context.WithCancel(context.Background())
	err := l.Start(ctx)

	var evicted *liveHandle
	f.mu.Lock()
	delete(f.liveStarting, uly)
	close(wait)
	if err != nil {
		if f.liveRetry == nil {
			f.liveRetry = make(map[string]time.Time, 4)
		}
		f.liveRetry[uly] = time.Now().Add(30 * time.Second)
		f.mu.Unlock()
		cancel()
		return f.restSnapshot(uly, p)
	}
	if f.lives == nil {
		f.lives = make(map[string]*liveHandle, maxLiveUnderlyings)
	}
	if len(f.lives) >= maxLiveUnderlyings {
		var oldestKey string
		var oldestTime time.Time
		for k, h := range f.lives {
			if oldestKey == "" || h.lastUsed.Before(oldestTime) {
				oldestKey, oldestTime = k, h.lastUsed
			}
		}
		if oldestKey != "" {
			evicted = f.lives[oldestKey]
			delete(f.lives, oldestKey)
		}
	}
	f.lives[uly] = &liveHandle{live: l, cancel: cancel, lastUsed: time.Now()}
	f.mu.Unlock()

	if evicted != nil {
		evicted.live.Close()
		evicted.cancel()
	}

	// bootstrap 期间设置页可能改过阈值：以最新参数为准。
	l.SetParams(f.params())
	return l.Snapshot(), nil
}

func (f *Fetcher) restSnapshot(uly string, p strategy.Params) (*Snapshot, error) {
	f.restMu.Lock()
	defer f.restMu.Unlock()

	f.mu.Lock()
	if f.rest == nil {
		f.rest = make(map[string]restEntry, 4)
	}
	if e, ok := f.rest[uly]; ok && time.Since(e.at) < 15*time.Second {
		f.mu.Unlock()
		return e.snap, nil
	}
	f.mu.Unlock()

	snap, err := FetchWithIV(f.C, uly, p, f.IVHist)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.rest[uly] = restEntry{snap: snap, at: time.Now()}
	f.mu.Unlock()
	return snap, nil
}

// SetParams 实现 ui.ParamSetter（Settings 页调用）。
func (f *Fetcher) SetParams(p strategy.Params) {
	f.mu.Lock()
	f.p = p
	lives := make([]*Live, 0, len(f.lives))
	for _, h := range f.lives {
		lives = append(lives, h.live)
	}
	f.mu.Unlock()
	for _, l := range lives {
		l.SetParams(p)
	}
}

// Params 当前参数（零值视为默认）。
func (f *Fetcher) Params() strategy.Params {
	return f.params()
}

// Close 释放所有 WS 连接（测试/退出时调用）。
func (f *Fetcher) Close() {
	f.mu.Lock()
	handles := make([]*liveHandle, 0, len(f.lives))
	for k, h := range f.lives {
		handles = append(handles, h)
		delete(f.lives, k)
	}
	f.mu.Unlock()
	for _, h := range handles {
		h.live.Close()
		h.cancel()
	}
}
