package bogdanfinn

import (
	"crypto/rand"
	"nexouyaduck/httpclient"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

type TlsClient struct {
	Client    tls_client.HttpClient
	ReqBefore handler
	Identity  BrowserIdentity
	ProxyURL  string
}

type handler func(r *fhttp.Request) error

// BrowserIdentity holds a self-consistent browser fingerprint used across both
// HTTP headers (User-Agent, Sec-CH-UA, Sec-CH-UA-Platform, Accept-Language) and
// the Goja VQD challenge sandbox (navigator.*, screen.*).
type BrowserIdentity struct {
	Major               int
	UserAgent           string
	SecChUA             string
	SecChUAPlatform     string
	SecChUAMobile       string
	NavigatorPlatform   string
	AcceptLanguage      string
	HardwareConcurrency int
	DeviceMemory        int
	ScreenWidth         int
	ScreenHeight        int
	AvailWidth          int
	AvailHeight         int
}

var (
	ipv6Once   sync.Once
	ipv6Prefix *net.IPNet
)

func initIPv6Subnet() {
	cidr := strings.TrimSpace(os.Getenv("IPV6_SUBNET"))
	if cidr == "" {
		return
	}
	_, ipnet, err := net.ParseCIDR(cidr)
	if err == nil && ipnet != nil && ipnet.IP.To4() == nil {
		ipv6Prefix = ipnet
	}
}

func randomIPv6FromSubnet() net.IP {
	ipv6Once.Do(initIPv6Subnet)
	if ipv6Prefix == nil {
		return nil
	}
	ip := make(net.IP, len(ipv6Prefix.IP))
	copy(ip, ipv6Prefix.IP)
	randBytes := make([]byte, len(ip))
	if _, err := rand.Read(randBytes); err != nil {
		return nil
	}
	for i := range ip {
		ip[i] = (ip[i] & ipv6Prefix.Mask[i]) | (randBytes[i] & ^ipv6Prefix.Mask[i])
	}
	return ip
}

func cryptoRandIntn(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(n))
	}
	return int(v.Int64())
}

// RandomBrowserIdentity returns a randomized, internally consistent desktop
// Chromium identity so concurrent sessions never share a static fingerprint.
func RandomBrowserIdentity() BrowserIdentity {
	majors := []int{148, 149, 150, 151, 152}
	major := majors[cryptoRandIntn(len(majors))]

	type osSpec struct {
		uaPart      string
		secPlatform string
		navPlatform string
	}
	osSpecs := []osSpec{
		{
			uaPart:      "Windows NT 10.0; Win64; x64",
			secPlatform: `"Windows"`,
			navPlatform: "Win32",
		},
		{
			uaPart:      "Macintosh; Intel Mac OS X 10_15_7",
			secPlatform: `"macOS"`,
			navPlatform: "MacIntel",
		},
		{
			uaPart:      "X11; Linux x86_64",
			secPlatform: `"Linux"`,
			navPlatform: "Linux x86_64",
		},
	}
	osWeights := []int{0, 0, 0, 1, 1, 2}
	chosenOS := osSpecs[osWeights[cryptoRandIntn(len(osWeights))]]

	type screenSpec struct {
		w, h, aw, ah int
	}
	screens := []screenSpec{
		{1920, 1080, 1920, 1040},
		{2560, 1440, 2560, 1400},
		{1536, 864, 1536, 824},
		{1440, 900, 1440, 875},
		{1680, 1050, 1680, 1010},
		{1920, 1200, 1920, 1160},
	}
	scr := screens[cryptoRandIntn(len(screens))]

	cores := []int{4, 8, 8, 12, 16}
	mems := []int{8, 8, 16, 16, 32}
	langs := []string{
		"en-US,en;q=0.9",
		"en-US,en;q=0.9,fa;q=0.8",
		"en-GB,en-US;q=0.9,en;q=0.8",
		"en-US,en;q=0.9,de;q=0.8",
	}

	ua := fmt.Sprintf("Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%d.0.0.0 Safari/537.36", chosenOS.uaPart, major)
	if customUA := os.Getenv("X_USER_AGENT"); customUA != "" {
		ua = customUA
	}

	return BrowserIdentity{
		Major:               major,
		UserAgent:           ua,
		SecChUA:             secChUA(major),
		SecChUAPlatform:     chosenOS.secPlatform,
		SecChUAMobile:       "?0",
		NavigatorPlatform:   chosenOS.navPlatform,
		AcceptLanguage:      langs[cryptoRandIntn(len(langs))],
		HardwareConcurrency: cores[cryptoRandIntn(len(cores))],
		DeviceMemory:        mems[cryptoRandIntn(len(mems))],
		ScreenWidth:         scr.w,
		ScreenHeight:        scr.h,
		AvailWidth:          scr.aw,
		AvailHeight:         scr.ah,
	}
}

func NewStdClient() *TlsClient {
	return NewStdClientWithIdentityAndProxy(RandomBrowserIdentity(), "")
}

func NewStdClientWithIdentity(id BrowserIdentity) *TlsClient {
	return NewStdClientWithIdentityAndProxy(id, "")
}

func NewStdClientWithIdentityAndProxy(id BrowserIdentity, proxyURL string) *TlsClient {
	dialer := net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	// Only bind random IPv6 local address when connecting directly (never when dialing 127.0.0.1 local proxy!)
	if proxyURL == "" {
		if localIP := randomIPv6FromSubnet(); localIP != nil {
			dialer.LocalAddr = &net.TCPAddr{IP: localIP}
		}
	}

	opts := []tls_client.HttpClientOption{
		tls_client.WithCookieJar(tls_client.NewCookieJar()),
		tls_client.WithRandomTLSExtensionOrder(),
		tls_client.WithTimeoutSeconds(60),
		tls_client.WithDialer(dialer),
		tls_client.WithClientProfile(profiles.Chrome_152),
	}
	if proxyURL != "" {
		opts = append(opts, tls_client.WithProxyUrl(proxyURL))
	}

	client, _ := tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)

	return &TlsClient{
		Client:   client,
		Identity: id,
		ProxyURL: proxyURL,
	}
}

const ChromeMajor = 152

var ChromeUA = fmt.Sprintf("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%d.0.0.0 Safari/537.36", ChromeMajor)

var ChromeSecChUA = secChUA(ChromeMajor)

func secChUA(m int) string {
	chars := []string{" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"}
	versions := []string{"8", "99", "24"}
	orders := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	order := orders[m%6]
	brands := make([]string, 3)
	brands[order[0]] = fmt.Sprintf(`"Not%sA%sBrand";v="%s"`, chars[m%11], chars[(m+1)%11], versions[m%3])
	brands[order[1]] = fmt.Sprintf(`"Chromium";v="%d"`, m)
	brands[order[2]] = fmt.Sprintf(`"Google Chrome";v="%d"`, m)
	return strings.Join(brands, ", ")
}

var chromeHeaderOrder = []string{
	"content-length", "cache-control", "sec-ch-ua-platform", "x-vqd-hash-1", "x-vqd-4", "x-fe-version",
	"x-fe-signals", "x-ddg-journey-id", "x-vqd-accept", "user-agent", "sec-ch-ua", "content-type",
	"sec-ch-ua-mobile", "upgrade-insecure-requests", "accept", "origin", "sec-fetch-site",
	"sec-fetch-mode", "sec-fetch-user", "sec-fetch-dest", "referer", "accept-encoding",
	"accept-language", "cookie", "priority",
}

func convertResponse(resp *fhttp.Response) *http.Response {
	response := &http.Response{
		Status:           resp.Status,
		StatusCode:       resp.StatusCode,
		Proto:            resp.Proto,
		ProtoMajor:       resp.ProtoMajor,
		ProtoMinor:       resp.ProtoMinor,
		Header:           http.Header(resp.Header),
		Body:             resp.Body,
		ContentLength:    resp.ContentLength,
		TransferEncoding: resp.TransferEncoding,
		Close:            resp.Close,
		Uncompressed:     resp.Uncompressed,
		Trailer:          http.Header(resp.Trailer),
	}
	return response
}

func (t *TlsClient) handleHeaders(req *fhttp.Request, headers httpclient.AuroraHeaders) {
	if headers == nil {
		return
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
}

func (t *TlsClient) handleCookies(req *fhttp.Request, cookies []*http.Cookie) {
	if cookies == nil {
		return
	}
	for _, c := range cookies {
		req.AddCookie(&fhttp.Cookie{
			Name:       c.Name,
			Value:      c.Value,
			Path:       c.Path,
			Domain:     c.Domain,
			Expires:    c.Expires,
			RawExpires: c.RawExpires,
			MaxAge:     c.MaxAge,
			Secure:     c.Secure,
			HttpOnly:   c.HttpOnly,
			SameSite:   fhttp.SameSite(c.SameSite),
			Raw:        c.Raw,
			Unparsed:   c.Unparsed,
		})
	}
}

func (t *TlsClient) Request(method httpclient.HttpMethod, url string, headers httpclient.AuroraHeaders, cookies []*http.Cookie, body io.Reader) (*http.Response, error) {
	req, err := fhttp.NewRequest(string(method), url, body)
	if err != nil {
		return nil, err
	}
	t.handleHeaders(req, headers)
	t.handleCookies(req, cookies)
	req.Header[fhttp.HeaderOrderKey] = chromeHeaderOrder
	if t.ReqBefore != nil {
		if err := t.ReqBefore(req); err != nil {
			return nil, err
		}
	}
	do, err := t.Client.Do(req)
	if err != nil {
		return nil, err
	}
	return convertResponse(do), nil
}

func (t *TlsClient) SetProxy(url string) error {
	t.ProxyURL = url
	return t.Client.SetProxy(url)
}
