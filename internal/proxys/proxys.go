package proxys

import (
	"sync"
	"time"
)

type IProxy struct {
	ips           []string
	static        []string             // 环境变量/proxies.txt 提供的固定出口
	dynamic       []string             // subproxy (sing-box) 池提供的 socks 出口
	directDynamic []string             // 纯 Go 直连代理池 (HTTP/SOCKS5) 出口
	bad           map[string]time.Time // 出口 -> 冷却截止时间
	failStreak    map[string]int       // 连续失败次数
	lastUsed      map[string]time.Time // 每个出口上次发请求的时间
	inFlight      map[string]int       // 每个出口当前并发请求数 (Least-Connections)
	lock          sync.Mutex
}

func NewIProxyIP(ips []string) IProxy {
	cp := append([]string(nil), ips...)
	return IProxy{
		ips:        cp,
		static:     cp,
		bad:        map[string]time.Time{},
		failStreak: map[string]int{},
		lastUsed:   map[string]time.Time{},
		inFlight:   map[string]int{},
	}
}

func (p *IProxy) rebuildLocked() {
	seen := make(map[string]bool, len(p.static)+len(p.dynamic)+len(p.directDynamic))
	merged := make([]string, 0, len(p.static)+len(p.dynamic)+len(p.directDynamic))
	for _, list := range [][]string{p.static, p.dynamic, p.directDynamic} {
		for _, item := range list {
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			merged = append(merged, item)
		}
	}
	p.ips = merged
}

// SetDynamic replaces the dynamic (sing-box subproxy) endpoints and rebuilds the pool.
func (p *IProxy) SetDynamic(socks []string) {
	if p == nil {
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	p.dynamic = append([]string(nil), socks...)
	p.rebuildLocked()
}

// SetDirectDynamic replaces the zero-dependency direct HTTP/SOCKS5 harvested proxies.
func (p *IProxy) SetDirectDynamic(direct []string) {
	if p == nil {
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	p.directDynamic = append([]string(nil), direct...)
	p.rebuildLocked()
}

func (p *IProxy) GetIPS() int {
	if p == nil {
		return 0
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	return len(p.ips)
}

func (p *IProxy) ActiveCount() int {
	if p == nil {
		return 0
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	now := time.Now()
	n := 0
	for _, ip := range p.ips {
		if until, cooling := p.bad[ip]; !cooling || now.After(until) {
			n++
		}
	}
	return n
}


func (p *IProxy) IsActiveAndOK(ip string) bool {
	if p == nil || ip == "" {
		return true
	}
	p.lock.Lock()
	defer p.lock.Unlock()

	found := false
	for _, active := range p.ips {
		if active == ip {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if p.bad == nil {
		return true
	}
	until, cooling := p.bad[ip]
	return !cooling || time.Now().After(until)
}

func (p *IProxy) IsOK(ip string) bool {
	if p == nil {
		return true
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	if p.bad == nil {
		return true
	}
	until, cooling := p.bad[ip]
	return !cooling || time.Now().After(until)
}

// GetProxyIP 轮询取下一个不在冷却期的出口; 全部冷却时取最早解冻的那个.
// Preserves exact round-robin semantics for unit tests while supporting high-concurrency.
func (p *IProxy) GetProxyIP() string {
	if p == nil {
		return ""
	}

	p.lock.Lock()
	defer p.lock.Unlock()

	if len(p.ips) == 0 {
		return ""
	}

	now := time.Now()
	best := 0
	for i, ip := range p.ips {
		until, cooling := p.bad[ip]
		if !cooling || now.After(until) {
			best = i
			break
		}
		if until.Before(p.bad[p.ips[best]]) {
			best = i
		}
	}
	proxyIp := p.ips[best]
	p.ips = append(append(p.ips[:best:best], p.ips[best+1:]...), proxyIp)
	if p.lastUsed == nil {
		p.lastUsed = map[string]time.Time{}
	}
	p.lastUsed[proxyIp] = now
	return proxyIp
}

// AcquireBestProxy selects the non-cooling proxy with the lowest active in-flight
// count and oldest lastUsed timestamp (Least-Connections + LRU load balancer)
// with zero artificial sleep when idle proxies are available.
func (p *IProxy) AcquireBestProxy() string {
	if p == nil {
		return ""
	}
	p.lock.Lock()
	defer p.lock.Unlock()

	if len(p.ips) == 0 {
		return ""
	}
	if p.inFlight == nil {
		p.inFlight = map[string]int{}
	}
	if p.lastUsed == nil {
		p.lastUsed = map[string]time.Time{}
	}

	now := time.Now()
	bestIdx := -1
	bestInFlight := 1 << 30
	var bestLastUsed time.Time

	for i, ip := range p.ips {
		until, cooling := p.bad[ip]
		if cooling && now.Before(until) {
			continue
		}
		inf := p.inFlight[ip]
		lu := p.lastUsed[ip]
		if bestIdx == -1 || inf < bestInFlight || (inf == bestInFlight && lu.Before(bestLastUsed)) {
			bestIdx = i
			bestInFlight = inf
			bestLastUsed = lu
		}
	}

	if bestIdx == -1 {
		// All cooling: pick the one that unfreezes earliest
		bestIdx = 0
		for i, ip := range p.ips {
			if p.bad[ip].Before(p.bad[p.ips[bestIdx]]) {
				bestIdx = i
			}
		}
	}

	chosen := p.ips[bestIdx]
	// Rotate chosen to end of slice for fair tie-breaking
	p.ips = append(append(p.ips[:bestIdx:bestIdx], p.ips[bestIdx+1:]...), chosen)
	p.inFlight[chosen]++
	p.lastUsed[chosen] = now
	return chosen
}

// ReleaseProxy decrements the active in-flight counter for the given proxy.
func (p *IProxy) ReleaseProxy(ip string) {
	if p == nil || ip == "" {
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	if p.inFlight != nil && p.inFlight[ip] > 0 {
		p.inFlight[ip]--
	}
}

func (p *IProxy) MarkBad(ip string, d time.Duration) {
	if p == nil || ip == "" {
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	if p.bad == nil {
		p.bad = map[string]time.Time{}
	}
	if p.failStreak == nil {
		p.failStreak = map[string]int{}
	}
	p.failStreak[ip]++
	p.bad[ip] = time.Now().Add(d)
}

func (p *IProxy) MarkGood(ip string) {
	if p == nil || ip == "" {
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	delete(p.bad, ip)
	if p.failStreak != nil {
		delete(p.failStreak, ip)
	}
}

func (p *IProxy) PaceIP(ip string, minGap time.Duration) {
	if p == nil || minGap <= 0 {
		return
	}
	p.lock.Lock()
	if p.lastUsed == nil {
		p.lastUsed = map[string]time.Time{}
	}
	now := time.Now()
	last := p.lastUsed[ip]
	var wait time.Duration
	if !last.IsZero() && now.Sub(last) < minGap {
		wait = minGap - now.Sub(last)
		p.lastUsed[ip] = last.Add(minGap)
	} else {
		p.lastUsed[ip] = now
	}
	p.lock.Unlock()

	if wait > 0 {
		time.Sleep(wait)
	}
}

func (p *IProxy) Dynamic() []string {
	if p == nil {
		return nil
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	out := make([]string, 0, len(p.dynamic)+len(p.directDynamic))
	out = append(out, p.dynamic...)
	out = append(out, p.directDynamic...)
	return out
}

func (p *IProxy) DirectDynamic() []string {
	if p == nil {
		return nil
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	return append([]string{}, p.directDynamic...)
}
