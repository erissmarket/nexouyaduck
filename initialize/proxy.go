package initialize

import (
	"bufio"
	"log"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"nexouyaduck/internal/duckgo"
	"nexouyaduck/internal/proxys"
	"nexouyaduck/internal/subproxy"
)

// SubProxyManager is the global sing-box + direct proxy harvester rotating pool.
var SubProxyManager *subproxy.Manager

func checkProxy() *proxys.IProxy {
	var proxies []string
	proxyUrl := strings.TrimSpace(os.Getenv("PROXY_URL"))
	if proxyUrl != "" {
		for _, p := range strings.Split(proxyUrl, ",") {
			if p = strings.TrimSpace(p); p != "" {
				proxies = append(proxies, p)
			}
		}
	}

	if _, err := os.Stat("proxies.txt"); err == nil {
		file, _ := os.Open("proxies.txt")
		defer file.Close()
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			proxy := strings.TrimSpace(scanner.Text())
			if proxy == "" || strings.HasPrefix(proxy, "#") {
				continue
			}
			if !strings.Contains(proxy, "://") {
				proxy = "socks5://" + proxy
			}
			parsedURL, err := url.Parse(proxy)
			if err != nil {
				slog.Warn("proxy url is invalid", "url", proxy, "err", err)
				continue
			}
			if parsedURL.Port() != "" {
				proxies = append(proxies, proxy)
			}
		}
	}

	if len(proxies) == 0 {
		proxy := strings.TrimSpace(os.Getenv("http_proxy"))
		if proxy == "" {
			proxy = strings.TrimSpace(os.Getenv("HTTP_PROXY"))
		}
		if proxy != "" {
			proxies = append(proxies, proxy)
		}
	}

	proxyIP := proxys.NewIProxyIP(proxies)

	// Boot the rotating subscription proxy pool (sing-box core + direct harvester).
	SubProxyManager = subproxy.New()
	// Harvest every health-check VQD challenge directly into GlobalSessionPool!
	SubProxyManager.OnWarmChallenge = duckgo.GlobalSessionPool.DepositFromHealthCheck

	if SubProxyManager.Enabled() {
		go func() {
			SubProxyManager.Start()
			lastSB := -1
			lastDir := -1
			for {
				sbList := SubProxyManager.Healthy()
				dirList := SubProxyManager.DirectHealthy()
				changed := false
				if len(sbList) != lastSB {
					if len(sbList) > 0 || lastSB <= 0 {
						proxyIP.SetDynamic(sbList)
						duckgo.GlobalSessionPool.PurgeStale(proxyIP.IsActiveAndOK)
						changed = true
					}
					lastSB = len(sbList)
				}
				if len(dirList) != lastDir {
					if len(dirList) > 0 || lastDir <= 0 {
						proxyIP.SetDirectDynamic(dirList)
						changed = true
					}
					lastDir = len(dirList)
				}
				if changed && (len(sbList) > 0 || len(dirList) > 0) {
					log.Printf("[subproxy] pool updated: %d sing-box socks + %d direct proxies (%d total active, %d warm VQD sessions)",
						len(sbList), len(dirList), proxyIP.ActiveCount(), duckgo.GlobalSessionPool.Size())
				}
				time.Sleep(3 * time.Second)
			}
		}()
		log.Printf("[subproxy] enabled: core=%s, v2ray_sources=%d, direct_sources=%d",
			SubProxyManager.Core(), len(subproxy.DefaultSubURLs), len(subproxy.DefaultDirectProxyURLs))
	} else {
		log.Printf("[subproxy] disabled via DISABLE_SUBS=1")
	}

	// Background session pre-warmer: keeps at least 8 warm VQD sessions ready in the pool
	// so incoming chat and image requests experience 0ms VQD initialization latency.
	go startSessionPrewarmer(&proxyIP)

	return &proxyIP
}

func startSessionPrewarmer(proxyIP *proxys.IProxy) {
	time.Sleep(2 * time.Second)
	for {
		if duckgo.GlobalSessionPool.Size() < 8 {
			pURL := proxyIP.AcquireBestProxy()
			sess, err := duckgo.GlobalSessionPool.CreateSession(pURL)
			proxyIP.ReleaseProxy(pURL)
			if err == nil && sess != nil {
				duckgo.GlobalSessionPool.MuPutNew(sess)
			}
			time.Sleep(1500 * time.Millisecond)
			continue
		}
		time.Sleep(8 * time.Second)
	}
}
