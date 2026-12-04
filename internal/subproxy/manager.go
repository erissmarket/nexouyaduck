// Package subproxy turns free public subscription configs (GitHub aggregators)
// into a rotating local SOCKS5 pool powered by the sing-box core, plus a
// zero-dependency Direct SOCKS5/HTTP proxy harvester verified against duck.ai.
package subproxy

import (
	"archive/zip"
	"context"
	"nexouyaduck/httpclient"
	"nexouyaduck/httpclient/bogdanfinn"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultSubURLs are auto-updating GitHub aggregators for V2Ray/VLESS/Reality/Hysteria2/Trojan/SS/Clash.
var DefaultSubURLs = []string{
	// Add your public or private subscription URLs here (one URL per line)
	// Example: "https://example.com/sub/vless.txt",
}

var DefaultDirectProxyURLs = []struct {
	URL    string
	Scheme string
}{}

func mirrorURL(u string) string {
	if strings.HasPrefix(u, "https://raw.githubusercontent.com/") {
		rest := strings.TrimPrefix(u, "https://raw.githubusercontent.com/")
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) == 3 {
			return "https://cdn.jsdelivr.net/gh/" + parts[0] + "/" + parts[1] + "@" + parts[2]
		}
	}
	return ""
}

func mirrorURLs(u string) []string {
	var out []string
	if m1 := mirrorURL(u); m1 != "" {
		out = append(out, m1)
		out = append(out, strings.Replace(m1, "https://cdn.jsdelivr.net/", "https://fastly.jsdelivr.net/", 1))
		out = append(out, strings.Replace(m1, "https://cdn.jsdelivr.net/", "https://gcore.jsdelivr.net/", 1))
	}
	if strings.HasPrefix(u, "https://raw.githubusercontent.com/") {
		out = append(out, "https://ghproxy.net/"+u)
	}
	return out
}

const (
	basePort      = 21000
	altBase       = 31000
	duckStatusURL = "https://duck.ai/duckchat/v1/status"
	maxSpares     = 1600
)

// WarmChallengeFunc is invoked whenever a proxy health-check receives a valid
// x-vqd-hash-1 challenge from duck.ai/duckchat/v1/status, allowing the caller
// to immediately deposit the warm client + solved VQD token into GlobalSessionPool.
type WarmChallengeFunc func(proxyURL string, client httpclient.AuroraHttpClient, id bogdanfinn.BrowserIdentity, rawChallenge string, vqd4 string)

// Manager owns the core process, the sing-box socks pool, and the direct proxy pool.
type Manager struct {
	mu              sync.Mutex
	coreBin         string
	cmd             *exec.Cmd
	cancel          context.CancelFunc
	newCmd          *exec.Cmd
	newCancel       context.CancelFunc
	rangeIdx        int
	cfgPath         string
	logPath         string
	healthy         []string
	directHealthy   []string
	nodeByPort      map[string]*Node
	spares          []*Node
	subURLs         []string
	poolSize        int
	refresh         time.Duration
	lastFetch       time.Time
	fetchErr        string
	enabled         bool
	stop            chan struct{}
	OnWarmChallenge WarmChallengeFunc
}

type Status struct {
	Enabled       bool      `json:"enabled"`
	Core          string    `json:"core"`
	Healthy       int       `json:"healthy_proxies"`
	DirectHealthy int       `json:"direct_healthy_proxies"`
	Spares        int       `json:"spare_nodes"`
	SubURLs       int       `json:"sub_sources"`
	LastFetch     time.Time `json:"last_fetch"`
	FetchError    string    `json:"fetch_error,omitempty"`
	Proxies       []string  `json:"proxies,omitempty"`
	DirectProxies []string  `json:"direct_proxies,omitempty"`
}

func New() *Manager {
	enabled := os.Getenv("DISABLE_SUBS") != "1"
	pool := 60
	if v := atoiOr(os.Getenv("PROXY_POOL"), 60); v > 0 && v <= 200 {
		pool = v
	}
	refresh := 5 * time.Minute
	if v, err := time.ParseDuration(os.Getenv("SUB_REFRESH")); err == nil && v >= 3*time.Minute {
		refresh = v
	}
	urls := DefaultSubURLs
	if v := strings.TrimSpace(os.Getenv("SUB_URLS")); v != "" {
		urls = nil
		for _, u := range strings.Split(v, ",") {
			if u = strings.TrimSpace(u); u != "" {
				urls = append(urls, u)
			}
		}
	}
	core := findCore()
	return &Manager{
		coreBin:  core,
		subURLs:  urls,
		poolSize: pool,
		refresh:  refresh,
		enabled:  enabled && len(urls) > 0,
		stop:     make(chan struct{}),
	}
}

func findCore() string {
	cands := []string{
		os.Getenv("SINGBOX_BIN"),
		"bin/sing-box", "./bin/sing-box", "sing-box", "./sing-box",
		"/app/bin/sing-box", "/usr/local/bin/sing-box", "/usr/bin/sing-box",
	}
	if runtime.GOOS == "windows" {
		cands = append([]string{"bin/sing-box.exe", "./bin/sing-box.exe", "sing-box.exe"}, cands...)
	}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	if p, err := exec.LookPath("sing-box"); err == nil {
		return p
	}
	return ""
}

func tryDownloadCore(dir string) string {
	_ = os.MkdirAll(dir, 0o755)
	versions := []string{"1.14.4", "1.14.3", "1.13.21", "1.12.24"}
	mirrors := []string{
		"https://github.com/SagerNet/sing-box/releases/download/v%s/%s",
		"https://ghproxy.net/https://github.com/SagerNet/sing-box/releases/download/v%s/%s",
		"https://mirror.ghproxy.com/https://github.com/SagerNet/sing-box/releases/download/v%s/%s",
	}

	client := &http.Client{Timeout: 90 * time.Second}

	for _, verNoV := range versions {
		ext := ".tar.gz"
		if runtime.GOOS == "windows" {
			ext = ".zip"
		}
		assetName := fmt.Sprintf("sing-box-%s-%s-%s%s", verNoV, runtime.GOOS, runtime.GOARCH, ext)
		folderName := fmt.Sprintf("sing-box-%s-%s-%s", verNoV, runtime.GOOS, runtime.GOARCH)

		for _, mirrorFmt := range mirrors {
			dlURL := fmt.Sprintf(mirrorFmt, verNoV, assetName)
			resp, err := client.Get(dlURL)
			if err != nil || resp == nil {
				continue
			}
			if resp.StatusCode != 200 {
				resp.Body.Close()
				continue
			}

			if runtime.GOOS == "windows" {
				tf, err := os.CreateTemp("", "sb-*.zip")
				if err != nil {
					resp.Body.Close()
					continue
				}
				_, copyErr := io.Copy(tf, resp.Body)
				resp.Body.Close()
				tf.Close()
				if copyErr != nil {
					os.Remove(tf.Name())
					continue
				}
				zf, err := zip.OpenReader(tf.Name())
				if err != nil {
					os.Remove(tf.Name())
					continue
				}
				var outPath string
				for _, f := range zf.File {
					if strings.HasSuffix(f.Name, "sing-box.exe") {
						rc, err := f.Open()
						if err != nil {
							break
						}
						target := filepath.Join(dir, "sing-box.exe")
						out, err := os.Create(target)
						if err == nil {
							io.Copy(out, rc)
							out.Close()
							outPath = target
						}
						rc.Close()
						break
					}
				}
				zf.Close()
				os.Remove(tf.Name())
				if outPath != "" {
					abs, _ := filepath.Abs(outPath)
					return abs
				}
			} else {
				tf, err := os.CreateTemp("", "sb-*.tar.gz")
				if err != nil {
					resp.Body.Close()
					continue
				}
				_, copyErr := io.Copy(tf, resp.Body)
				resp.Body.Close()
				tf.Close()
				if copyErr != nil {
					os.Remove(tf.Name())
					continue
				}
				targetBin := filepath.Join(dir, "sing-box")
				err = exec.Command("tar", "xzf", tf.Name(), "-C", dir, "--strip-components=1", folderName+"/sing-box").Run()
				if err != nil {
					if err2 := exec.Command("tar", "xzf", tf.Name(), "-C", dir).Run(); err2 == nil {
						matches, _ := filepath.Glob(filepath.Join(dir, "sing-box-*", "sing-box"))
						if len(matches) > 0 {
							_ = os.Rename(matches[0], targetBin)
						}
					}
				}
				os.Remove(tf.Name())
				if st, err := os.Stat(targetBin); err == nil && st.Size() > 1024*1024 {
					_ = os.Chmod(targetBin, 0o755)
					abs, _ := filepath.Abs(targetBin)
					return abs
				}
			}
		}
	}
	return ""
}

func atoiOr(s string, def int) int {
	if s == "" {
		return def
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return def
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func (m *Manager) Start() {
	if !m.enabled {
		return
	}
	go func() {
		m.harvestDirectProxies()
	}()

	go func() {
		m.mu.Lock()
		hasBin := m.coreBin != ""
		m.mu.Unlock()
		if !hasBin {
			fmt.Println("[subproxy] sing-box binary not found locally, downloading latest release...")
			if bin := tryDownloadCore("bin"); bin != "" {
				m.mu.Lock()
				m.coreBin = bin
				m.mu.Unlock()
				fmt.Printf("[subproxy] downloaded sing-box to %s\n", bin)
			} else if bin := tryDownloadCore("."); bin != "" {
				m.mu.Lock()
				m.coreBin = bin
				m.mu.Unlock()
				fmt.Printf("[subproxy] downloaded sing-box to %s\n", bin)
			} else {
				fmt.Println("[subproxy] sing-box download unavailable; relying on pure-Go Direct Proxy Pool")
			}
		}
		ok := m.cycle(true)
		if !ok {
			time.Sleep(30 * time.Second)
			m.cycle(false)
		}
		go m.loop()
	}()
}

func (m *Manager) loop() {
	t := time.NewTicker(90 * time.Second)
	defer t.Stop()
	var lastRefresh time.Time
	var lastDirectRefresh time.Time
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.mu.Lock()
			empty := len(m.healthy) == 0
			directEmpty := len(m.directHealthy) < 6
			m.mu.Unlock()

			if directEmpty || time.Since(lastDirectRefresh) >= m.refresh {
				go m.harvestDirectProxies()
				lastDirectRefresh = time.Now()
			}
			if empty || time.Since(lastRefresh) >= m.refresh {
				m.cycle(false)
				lastRefresh = time.Now()
			}
		}
	}
}

func (m *Manager) harvestDirectProxies() {
	client := &http.Client{Timeout: 15 * time.Second}
	var mu sync.Mutex
	var candidates []string
	seen := make(map[string]bool)

	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, src := range DefaultDirectProxyURLs {
		wg.Add(1)
		go func(rawURL, scheme string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			urlsToTry := append([]string{rawURL}, mirrorURLs(rawURL)...)
			for _, u := range urlsToTry {
				resp, err := client.Get(u)
				if err != nil || resp == nil {
					continue
				}
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
				sc := resp.StatusCode
				resp.Body.Close()
				if sc == 200 && len(body) > 0 {
					parsed := ParseDirectProxyList(string(body), scheme)
					mu.Lock()
					for _, p := range parsed {
						if !seen[p] {
							seen[p] = true
							candidates = append(candidates, p)
						}
					}
					mu.Unlock()
					break
				}
			}
		}(src.URL, src.Scheme)
	}
	wg.Wait()

	if len(candidates) == 0 {
		return
	}

	rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
	if len(candidates) > 400 {
		candidates = candidates[:400]
	}

	// Stage 1: Ultra-fast TCP ping pre-screen (1.2s timeout, 64 concurrent workers)
	type tcpOk struct {
		proxyURL string
		pingMs   int64
	}
	tcpCh := make(chan tcpOk, len(candidates))
	tcpSem := make(chan struct{}, 64)
	var twg sync.WaitGroup
	for _, cand := range candidates {
		twg.Add(1)
		go func(pURL string) {
			defer twg.Done()
			tcpSem <- struct{}{}
			defer func() { <-tcpSem }()
			idx := strings.Index(pURL, "://")
			if idx < 0 {
				return
			}
			hostPort := pURL[idx+3:]
			start := time.Now()
			c, err := net.DialTimeout("tcp", hostPort, 1200*time.Millisecond)
			if err == nil {
				c.Close()
				tcpCh <- tcpOk{proxyURL: pURL, pingMs: time.Since(start).Milliseconds()}
			}
		}(cand)
	}
	twg.Wait()
	close(tcpCh)

	var aliveTCP []tcpOk
	for item := range tcpCh {
		aliveTCP = append(aliveTCP, item)
	}
	sort.Slice(aliveTCP, func(i, j int) bool { return aliveTCP[i].pingMs < aliveTCP[j].pingMs })
	if len(aliveTCP) > 120 {
		aliveTCP = aliveTCP[:120]
	}

	// Stage 2: Full Chrome uTLS probe against duck.ai/duckchat/v1/status + VQD pre-warm
	type probeRes struct {
		proxyURL string
		ms       int64
	}
	resCh := make(chan probeRes, len(aliveTCP))
	probeSem := make(chan struct{}, 24)
	var pwg sync.WaitGroup

	for _, cand := range aliveTCP {
		pwg.Add(1)
		go func(pURL string) {
			defer pwg.Done()
			probeSem <- struct{}{}
			defer func() { <-probeSem }()
			start := time.Now()
			if m.probeAndWarmProxy(pURL) {
				resCh <- probeRes{proxyURL: pURL, ms: time.Since(start).Milliseconds()}
			}
		}(cand.proxyURL)
	}
	pwg.Wait()
	close(resCh)

	var verified []probeRes
	for r := range resCh {
		verified = append(verified, r)
	}
	sort.Slice(verified, func(i, j int) bool { return verified[i].ms < verified[j].ms })
	if len(verified) > 80 {
		verified = verified[:80]
	}

	out := make([]string, 0, len(verified))
	for _, v := range verified {
		out = append(out, v.proxyURL)
	}
	if len(out) > 0 {
		m.mu.Lock()
		m.directHealthy = out
		m.lastFetch = time.Now()
		m.mu.Unlock()
		fmt.Printf("[subproxy] direct harvester verified %d fast duck.ai proxies\n", len(out))
	}
}

// fastTCPFilter pre-screens parsed subscription nodes by strict schema validity
// AND real TCP handshake RTT (<1.2s), returning only live servers sorted by lowest ping!
func fastTCPFilter(all []*Node, maxProbe int, maxKeep int) []*Node {
	var valid []*Node
	for _, nd := range all {
		if nd.IsStrictValidForSingBox() {
			valid = append(valid, nd)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	rand.Shuffle(len(valid), func(i, j int) { valid[i], valid[j] = valid[j], valid[i] })
	if len(valid) > maxProbe {
		valid = valid[:maxProbe]
	}

	ch := make(chan *Node, len(valid))
	sem := make(chan struct{}, 64)
	var wg sync.WaitGroup
	for _, nd := range valid {
		wg.Add(1)
		go func(n *Node) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			addr := net.JoinHostPort(n.Server, strconv.Itoa(n.Port))
			start := time.Now()
			conn, err := net.DialTimeout("tcp", addr, 1200*time.Millisecond)
			if err == nil {
				conn.Close()
				n.PingMs = time.Since(start).Milliseconds()
				ch <- n
			}
		}(nd)
	}
	wg.Wait()
	close(ch)

	var alive []*Node
	for n := range ch {
		alive = append(alive, n)
	}
	sort.Slice(alive, func(i, j int) bool { return alive[i].PingMs < alive[j].PingMs })
	if len(alive) > maxKeep {
		alive = alive[:maxKeep]
	}
	return alive
}

// cycle: fetch -> TCP pre-filter -> build config -> restart core -> health check -> publish.
func (m *Manager) cycle(initial bool) bool {
	rawNodes := m.fetchAll()
	if len(rawNodes) == 0 {
		return false
	}
	m.mu.Lock()
	m.lastFetch = time.Now()
	coreBin := m.coreBin
	m.mu.Unlock()

	var subDirect []string
	for _, nd := range rawNodes {
		if (nd.Proto == "socks" || nd.Proto == "http") && nd.Username == "" && nd.Password == "" {
			scheme := "socks5"
			if nd.Proto == "http" {
				scheme = "http"
			}
			subDirect = append(subDirect, fmt.Sprintf("%s://%s:%d", scheme, nd.Server, nd.Port))
		}
	}
	if len(subDirect) > 0 {
		go m.probeExtraDirect(subDirect)
	}

	if coreBin == "" {
		return false
	}

	// Pre-filter nodes by strict schema validity + fast TCP reachability!
	nodes := fastTCPFilter(rawNodes, 480, maxSpares)
	if len(nodes) == 0 {
		return false
	}

	m.mu.Lock()
	m.rangeIdx = 1 - m.rangeIdx
	rangeIdx := m.rangeIdx
	m.mu.Unlock()
	base := basePort
	if rangeIdx == 1 {
		base = altBase
	}

	pick := pickNodes(nodes, m.poolSize, base)
	spares := filterSpares(nodes, pick, maxSpares)
	if len(pick) == 0 {
		m.killCandidate()
		return false
	}
	if err := m.runCore(pick); err != nil {
		m.mu.Lock()
		m.fetchErr = "core: " + err.Error()
		m.mu.Unlock()
		m.killCandidate()
		return false
	}
	healthy, dead := m.healthCheck(pick)
	fmt.Printf("[subproxy] sing-box initial probe: %d healthy, %d dead\n", len(healthy), len(dead))

	target := m.poolSize / 2
	if target < 12 {
		target = 12
	}
	for rounds := 0; len(healthy) < target && len(spares) > 0 && rounds < 6 && len(dead) > 0; rounds++ {
		n := len(dead)
		if n > len(spares) {
			n = len(spares)
		}
		for i := 0; i < n; i++ {
			for j := range pick {
				if pick[j].port == dead[i] {
					pick[j] = pickedNode{node: spares[i], port: dead[i]}
					break
				}
			}
		}
		spares = spares[n:]
		if err := m.runCore(pick); err != nil {
			break
		}
		healthy, dead = m.healthCheck(pick)
	}
	m.mu.Lock()
	if len(healthy) > 0 {
		old := m.cmd
		oldCancel := m.cancel
		m.cmd = m.newCmd
		m.cancel = m.newCancel
		m.newCmd = nil
		m.nodeByPort = map[string]*Node{}
		for _, n := range pick {
			m.nodeByPort[fmt.Sprintf("127.0.0.1:%d", n.port)] = n.node
		}
		m.healthy = healthy
		m.spares = spares
		m.fetchErr = ""
		m.mu.Unlock()
		stopCmd(old)
		if oldCancel != nil {
			oldCancel()
		}
		return true
	}
	m.mu.Unlock()
	m.killCandidate()
	m.mu.Lock()
	m.spares = spares
	m.mu.Unlock()
	return false
}

func (m *Manager) probeExtraDirect(cands []string) {
	if len(cands) > 100 {
		cands = cands[:100]
	}
	var good []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 20)
	for _, c := range cands {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if m.probeAndWarmProxy(p) {
				mu.Lock()
				good = append(good, p)
				mu.Unlock()
			}
		}(c)
	}
	wg.Wait()
	if len(good) > 0 {
		m.mu.Lock()
		seen := make(map[string]bool)
		for _, x := range m.directHealthy {
			seen[x] = true
		}
		for _, x := range good {
			if !seen[x] {
				seen[x] = true
				m.directHealthy = append(m.directHealthy, x)
			}
		}
		m.mu.Unlock()
	}
}

func (m *Manager) killCandidate() {
	m.mu.Lock()
	c := m.newCmd
	cc := m.newCancel
	m.newCmd = nil
	m.mu.Unlock()
	stopCmd(c)
	if cc != nil {
		cc()
	}
}

type pickedNode struct {
	node *Node
	port int
}

func pickNodes(all []*Node, n int, base int) []pickedNode {
	var reality, hy2, vlessTLS, rest []*Node
	for _, nd := range all {
		switch {
		case nd.Proto == "hysteria2" || nd.Proto == "tuic":
			hy2 = append(hy2, nd)
		case nd.Security == "reality":
			reality = append(reality, nd)
		case nd.Proto == "vless" && nd.Security == "tls":
			vlessTLS = append(vlessTLS, nd)
		default:
			rest = append(rest, nd)
		}
	}
	var out []pickedNode
	add := func(list []*Node) {
		for _, nd := range list {
			if len(out) >= n {
				return
			}
			out = append(out, pickedNode{node: nd, port: base + len(out)})
		}
	}
	add(reality)
	add(hy2)
	add(vlessTLS)
	add(rest)
	return out
}

func filterSpares(all []*Node, picked []pickedNode, limit int) []*Node {
	used := map[string]bool{}
	for _, p := range picked {
		used[p.node.Raw] = true
	}
	var sp []*Node
	for _, nd := range all {
		if !used[nd.Raw] {
			sp = append(sp, nd)
			if len(sp) >= limit {
				break
			}
		}
	}
	return sp
}

func (m *Manager) fetchAll() []*Node {
	client := &http.Client{Timeout: 20 * time.Second}
	var mu sync.Mutex
	var nodes []*Node
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, u := range m.subURLs {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fetch := func(fu string) ([]byte, int, error) {
				r, err := client.Get(fu)
				if err != nil {
					return nil, 0, err
				}
				b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
				sc := r.StatusCode
				r.Body.Close()
				return b, sc, err
			}
			b, sc, err := fetch(u)
			if err != nil || sc != 200 {
				for _, mURL := range mirrorURLs(u) {
					b, sc, err = fetch(mURL)
					if err == nil && sc == 200 {
						break
					}
				}
				if err != nil || sc != 200 {
					return
				}
			}
			ns := ParseSubText(string(b))
			if len(ns) == 0 {
				var urls2 []string
				if json.Unmarshal(b, &urls2) == nil && len(urls2) > 0 {
					n := 0
					for _, u2 := range urls2 {
						if n >= 10 {
							break
						}
						if !strings.HasPrefix(u2, "http") {
							continue
						}
						if b2, sc2, err2 := fetch(u2); err2 == nil && sc2 == 200 {
							ns = append(ns, ParseSubText(string(b2))...)
							n++
						}
					}
				}
			}
			mu.Lock()
			nodes = append(nodes, ns...)
			mu.Unlock()
		}(u)
	}
	wg.Wait()
	seen := map[string]bool{}
	var uniq []*Node
	for _, n := range nodes {
		key := n.Proto + ":" + n.Server + ":" + fmt.Sprint(n.Port) + ":" + n.UUID + n.Password
		if seen[key] {
			continue
		}
		seen[key] = true
		uniq = append(uniq, n)
	}
	return uniq
}

// ---------- sing-box config generation ----------

func sbTLS(n *Node) map[string]any {
	if n.Security == "" && n.Port != 443 {
		return nil
	}
	t := map[string]any{"enabled": true}
	if n.SNI != "" {
		t["server_name"] = n.SNI
	}
	if n.Insecure {
		t["insecure"] = true
	}
	if n.Security == "reality" {
		if n.Fp == "" {
			n.Fp = "chrome"
		}
	}
	if n.Fp != "" && n.Fp != "none" {
		fp := strings.ToLower(n.Fp)
		switch fp {
		case "chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random", "randomized":
		default:
			fp = "chrome"
		}
		t["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
	}
	if n.Security == "reality" && n.Pbk != "" {
		t["reality"] = map[string]any{"enabled": true, "public_key": n.Pbk, "short_id": n.Sid}
	}
	return t
}

func sbTransport(n *Node) map[string]any {
	switch n.Net {
	case "ws":
		tr := map[string]any{"type": "ws"}
		if n.Path != "" {
			tr["path"] = n.Path
		}
		if n.Host != "" {
			tr["headers"] = map[string]any{"Host": n.Host}
		}
		return tr
	case "grpc":
		tr := map[string]any{"type": "grpc"}
		if n.SvcName != "" {
			tr["service_name"] = n.SvcName
		}
		return tr
	case "http", "h2":
		tr := map[string]any{"type": "http"}
		if n.Host != "" {
			tr["host"] = strings.Split(n.Host, ",")[0]
		}
		if n.Path != "" {
			tr["path"] = n.Path
		}
		return tr
	}
	return nil
}

func sbOutbound(tag string, n *Node) (map[string]any, error) {
	base := map[string]any{"tag": tag, "server": n.Server, "server_port": n.Port}
	tls := sbTLS(n)
	tr := sbTransport(n)
	switch n.Proto {
	case "vmess":
		base["type"] = "vmess"
		base["uuid"] = n.UUID
		base["alter_id"] = n.AlterID
		base["security"] = "auto"
	case "vless":
		base["type"] = "vless"
		base["uuid"] = n.UUID
		if strings.HasPrefix(n.Flow, "xtls-rprx-vision") {
			base["flow"] = "xtls-rprx-vision"
		}
	case "trojan":
		base["type"] = "trojan"
		base["password"] = n.Password
	case "shadowsocks":
		base["type"] = "shadowsocks"
		base["method"] = n.Method
		base["password"] = n.Password
	case "socks":
		base["type"] = "socks"
		if n.Username != "" {
			base["username"] = n.Username
			base["password"] = n.Password
		}
		return base, nil
	case "http":
		base["type"] = "http"
		if n.Username != "" {
			base["username"] = n.Username
			base["password"] = n.Password
		}
		if tls != nil {
			base["tls"] = tls
		}
		return base, nil
	case "hysteria2":
		base["type"] = "hysteria2"
		base["password"] = n.Password
		base["tls"] = map[string]any{"enabled": true}
		if n.SNI != "" {
			base["tls"].(map[string]any)["server_name"] = n.SNI
		}
		if n.Insecure {
			base["tls"].(map[string]any)["insecure"] = true
		}
		return base, nil
	case "tuic":
		base["type"] = "tuic"
		base["uuid"] = n.UUID
		base["password"] = n.Password
		base["congestion_control"] = "bbr"
		base["tls"] = map[string]any{"enabled": true}
		if n.SNI != "" {
			base["tls"].(map[string]any)["server_name"] = n.SNI
		}
		if n.Insecure {
			base["tls"].(map[string]any)["insecure"] = true
		}
		return base, nil
	default:
		return nil, fmt.Errorf("proto %s", n.Proto)
	}
	if tls != nil && n.Proto != "shadowsocks" {
		base["tls"] = tls
	}
	if tr != nil {
		base["transport"] = tr
	}
	return base, nil
}

// BuildConfig builds the full sing-box config for the picked nodes, including
// a direct-out outbound so DNS resolution inside sing-box never deadlocks on outbounds[0].
func BuildConfig(picked []pickedNode) ([]byte, error) {
	var inbounds, outbounds, rules []map[string]any
	for _, p := range picked {
		inTag := fmt.Sprintf("in-%d", p.port)
		outTag := fmt.Sprintf("out-%d", p.port)
		inbounds = append(inbounds, map[string]any{
			"type": "socks", "tag": inTag, "listen": "127.0.0.1", "listen_port": p.port,
		})
		ob, err := sbOutbound(outTag, p.node)
		if err != nil {
			continue
		}
		outbounds = append(outbounds, ob)
		rules = append(rules, map[string]any{"inbound": []string{inTag}, "outbound": outTag})
	}
	if len(outbounds) == 0 {
		return nil, fmt.Errorf("no valid outbounds")
	}
	outbounds = append(outbounds, map[string]any{
		"type": "direct",
		"tag":  "direct-out",
	})
	cfg := map[string]any{
		"log": map[string]any{"level": "warn"},
		"dns": map[string]any{
			"servers": []map[string]any{
				{"tag": "default", "address": "8.8.8.8", "detour": "direct-out"},
			},
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": map[string]any{
			"rules": rules,
			"final": "direct-out",
		},
	}
	b, _ := json.Marshal(cfg)
	return b, nil
}

// filterValidPickedWithSingBoxCheck validates picked nodes with `sing-box check`.
// If any single node causes a schema error, it bisects the slice to drop only the bad node.
func filterValidPickedWithSingBoxCheck(coreBin string, dir string, ridx int, picked []pickedNode) []pickedNode {
	if len(picked) == 0 {
		return nil
	}
	cfg, err := BuildConfig(picked)
	if err != nil {
		return nil
	}
	testPath := filepath.Join(dir, fmt.Sprintf("singbox_check_%d.json", ridx))
	if err := os.WriteFile(testPath, cfg, 0o600); err != nil {
		return picked
	}
	defer os.Remove(testPath)

	if err := exec.Command(coreBin, "check", "-c", testPath).Run(); err == nil {
		return picked
	}
	if len(picked) == 1 {
		return nil
	}
	mid := len(picked) / 2
	left := filterValidPickedWithSingBoxCheck(coreBin, dir, ridx, picked[:mid])
	right := filterValidPickedWithSingBoxCheck(coreBin, dir, ridx, picked[mid:])
	return append(left, right...)
}

func (m *Manager) runCore(picked []pickedNode) error {
	dir := "."
	m.mu.Lock()
	ridx := m.rangeIdx
	coreBin := m.coreBin
	m.mu.Unlock()
	if coreBin == "" {
		return fmt.Errorf("no sing-box core binary")
	}

	validPicked := filterValidPickedWithSingBoxCheck(coreBin, dir, ridx, picked)
	if len(validPicked) == 0 {
		return fmt.Errorf("no nodes passed sing-box check")
	}

	cfg, err := BuildConfig(validPicked)
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(dir, fmt.Sprintf("singbox_config_%d.json", ridx))
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return err
	}
	m.cfgPath = cfgPath
	m.killCandidate()

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, coreBin, "run", "-c", cfgPath, "-D", dir)
	logf, _ := os.OpenFile(filepath.Join(dir, fmt.Sprintf("singbox_%d.log", ridx)), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	m.mu.Lock()
	m.newCmd = cmd
	m.newCancel = cancel
	m.mu.Unlock()

	deadline := time.Now().Add(10 * time.Second)
	up := 0
	for time.Now().Before(deadline) {
		up = 0
		for _, p := range validPicked {
			if isPortOpen(p.port) {
				up++
			}
		}
		if up >= len(validPicked) {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	if up > 0 {
		return nil
	}
	return fmt.Errorf("core ports did not open in time (%d/%d)", up, len(validPicked))
}

func stopCmd(c *exec.Cmd) {
	if c == nil || c.Process == nil {
		return
	}
	_ = c.Process.Kill()
	_ = c.Wait()
}

func isPortOpen(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (m *Manager) healthCheck(picked []pickedNode) (healthy []string, dead []int) {
	type res struct {
		port int
		ok   bool
		ms   int64
	}
	ch := make(chan res, len(picked))
	sem := make(chan struct{}, 20)
	var wg sync.WaitGroup
	for _, p := range picked {
		wg.Add(1)
		go func(p pickedNode) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			start := time.Now()
			pURL := fmt.Sprintf("socks5://127.0.0.1:%d", p.port)
			ok := m.probeAndWarmProxy(pURL)
			ch <- res{p.port, ok, time.Since(start).Milliseconds()}
		}(p)
	}
	wg.Wait()
	close(ch)
	var rs []res
	for r := range ch {
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].ok != rs[j].ok {
			return rs[i].ok
		}
		return rs[i].ms < rs[j].ms
	})
	for _, r := range rs {
		if r.ok {
			healthy = append(healthy, fmt.Sprintf("socks5://127.0.0.1:%d", r.port))
		} else {
			dead = append(dead, r.port)
		}
	}
	return
}

// probeAndWarmProxy tests proxyURL using bogdanfinn.TlsClient (Chrome uTLS)
// against https://duck.ai/duckchat/v1/status. When HTTP 200 + x-vqd-hash-1 is
// returned, it immediately triggers OnWarmChallenge so the VQD token is saved!
func (m *Manager) probeAndWarmProxy(proxyURL string) bool {
	id := bogdanfinn.RandomBrowserIdentity()
	client := bogdanfinn.NewStdClientWithIdentityAndProxy(id, proxyURL)

	header := make(httpclient.AuroraHeaders)
	header.Set("accept", "*/*")
	header.Set("accept-language", id.AcceptLanguage)
	header.Set("cache-control", "no-store")
	header.Set("origin", "https://duck.ai")
	header.Set("referer", "https://duck.ai/")
	header.Set("sec-ch-ua", id.SecChUA)
	header.Set("sec-ch-ua-mobile", id.SecChUAMobile)
	header.Set("sec-ch-ua-platform", id.SecChUAPlatform)
	header.Set("sec-fetch-dest", "empty")
	header.Set("sec-fetch-mode", "cors")
	header.Set("sec-fetch-site", "same-origin")
	header.Set("user-agent", id.UserAgent)
	header.Set("x-vqd-accept", "1")

	resp, err := client.Request(httpclient.GET, duckStatusURL, header, nil, nil)
	if err != nil || resp == nil {
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return false
	}
	vqdChallenge := resp.Header.Get("x-vqd-hash-1")
	if vqdChallenge == "" {
		return false
	}
	if m != nil && m.OnWarmChallenge != nil {
		m.OnWarmChallenge(proxyURL, client, id, vqdChallenge, resp.Header.Get("x-vqd-4"))
	}
	return true
}

func (m *Manager) Healthy() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.healthy...)
}

func (m *Manager) DirectHealthy() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.directHealthy...)
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{
		Enabled:       m.enabled,
		Core:          m.coreBin,
		Healthy:       len(m.healthy),
		DirectHealthy: len(m.directHealthy),
		Spares:        len(m.spares),
		SubURLs:       len(m.subURLs),
		LastFetch:     time.Time(m.lastFetch),
		FetchError:    m.fetchErr,
		Proxies:       append([]string(nil), m.healthy...),
		DirectProxies: append([]string(nil), m.directHealthy...),
	}
}

func (m *Manager) ForceRefresh() {
	if m.enabled {
		go m.harvestDirectProxies()
		go m.cycle(false)
	}
}

func (m *Manager) Enabled() bool { return m.enabled }

func (m *Manager) Core() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.coreBin
}
