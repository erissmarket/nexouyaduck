package duckgo

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"nexouyaduck/httpclient"
	"nexouyaduck/httpclient/bogdanfinn"
	duckgotypes "nexouyaduck/typings/duckgo"
	officialtypes "nexouyaduck/typings/official"
	"nexouyaduck/util"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	FEVersion     = &XqdgToken{}
	UA            = bogdanfinn.ChromeUA
	bundleStack   string
	bundleStackMu sync.RWMutex
	bundleRe      = regexp.MustCompile(`entry\.duckai\.[0-9a-f]+\.js`)
)

type XqdgToken struct {
	Token    string     `json:"token"`
	M        sync.Mutex `json:"-"`
	ExpireAt time.Time  `json:"expire"`
}

// ---------- VQD Session Pool & Token Chaining Engine ----------

const (
	maxChatsPerSession  = 20
	maxImagesPerSession = 1
	maxSessionIdle      = 14 * time.Minute
	maxSessionAge       = 30 * time.Minute
	maxPoolSize         = 256
)

// DuckSession represents a warm, reusable browser session with CookieJar,
// consistent BrowserIdentity, JourneyID, and chained X-Vqd-Hash-1 token.
type DuckSession struct {
	ID           string
	Client       httpclient.AuroraHttpClient
	ProxyURL     string
	Identity     bogdanfinn.BrowserIdentity
	VQDHashToken string // pre-solved X-Vqd-Hash-1 ready for the next POST /chat
	VQD4Token    string // optional X-Vqd-4 header value
	FEVersion    string
	BundleStack  string
	JourneyID    string
	CreatedAt    time.Time
	LastUsedAt   time.Time
	ChatCount    int
	ImageCount   int
}

type SessionPool struct {
	mu       sync.Mutex
	sessions []*DuckSession
}

var GlobalSessionPool = &SessionPool{
	sessions: make([]*DuckSession, 0, maxPoolSize),
}

func (s *DuckSession) isValid(now time.Time, forImage bool) bool {
	if s == nil || s.Client == nil || s.VQDHashToken == "" {
		return false
	}
	if now.Sub(s.LastUsedAt) > maxSessionIdle || now.Sub(s.CreatedAt) > maxSessionAge {
		return false
	}
	if s.ChatCount >= maxChatsPerSession {
		return false
	}
	if forImage && (s.ImageCount >= maxImagesPerSession || s.ChatCount > 2) {
		return false
	}
	return true
}

// TryCheckout pops a warm, ready session from the pool in O(1)/O(N) without network I/O.

func (p *SessionPool) PurgeStale(isProxyActive func(string) bool) {
	if isProxyActive == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	kept := p.sessions[:0]
	for _, s := range p.sessions {
		if s.isValid(now, false) && (s.ProxyURL == "" || isProxyActive(s.ProxyURL)) {
			kept = append(kept, s)
		}
	}
	p.sessions = kept
}

func (p *SessionPool) TryCheckout(forImage bool, forceDirect bool, isProxyOK func(string) bool) *DuckSession {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	kept := p.sessions[:0]
	var chosen *DuckSession

	for _, s := range p.sessions {
		if !s.isValid(now, forImage) {
			continue
		}
		if chosen == nil {
			if forceDirect && s.ProxyURL != "" {
				kept = append(kept, s)
				continue
			}
			if isProxyOK != nil && !isProxyOK(s.ProxyURL) {
				continue
			}
			chosen = s
			continue
		}
		kept = append(kept, s)
	}
	p.sessions = kept
	return chosen
}

// CreateSession initializes a brand-new DuckSession on the given proxyURL,
// binds the proxy at construction time, and solves the initial VQD challenge.
func (p *SessionPool) CreateSession(proxyURL string) (*DuckSession, error) {
	id := bogdanfinn.RandomBrowserIdentity()
	client := bogdanfinn.NewStdClientWithIdentityAndProxy(id, proxyURL)

	now := time.Now()
	sess := &DuckSession{
		ID:         "sess_" + RandomHex(8),
		Client:     client,
		ProxyURL:   proxyURL,
		Identity:   id,
		JourneyID:  RandomHex(16),
		CreatedAt:  now,
		LastUsedAt: now,
	}

	// Fast path: if FEVersion is already cached and fresh (<25m), skip downloading
	// the 300KB homepage HTML on every session creation and go straight to /status!
	fe := feVersionCache()
	fe.M.Lock()
	cachedFE := fe.Token
	feFresh := cachedFE != "" && fe.ExpireAt.After(now)
	fe.M.Unlock()

	if feFresh {
		sess.FEVersion = cachedFE
		sess.BundleStack = vqdStack()
	} else {
		if err := warmSessionWithIdentity(client, id, sess); err != nil {
			if cachedFE == "" {
				// Use fallback FE version format if homepage is momentarily unreachable
				sess.FEVersion = "duckai-live"
			} else {
				sess.FEVersion = cachedFE
			}
			sess.BundleStack = vqdStack()
		}
	}

	statusResp, err := postStatusWithIdentity(client, id)
	if err != nil {
		return nil, err
	}
	defer statusResp.Body.Close()

	vqdChallenge := statusResp.Header.Get("x-vqd-hash-1")
	if vqdChallenge == "" {
		return nil, fmt.Errorf("no x-vqd-hash-1 token from status (http %d)", statusResp.StatusCode)
	}
	solved, err := GenerateVQDHashWithIdentity(vqdChallenge, id, sess.BundleStack)
	if err != nil {
		return nil, err
	}
	sess.VQDHashToken = solved
	sess.VQD4Token = statusResp.Header.Get("x-vqd-4")
	sess.LastUsedAt = time.Now()
	return sess, nil
}

// DepositFromHealthCheck turns a successful health-check probe into a ready-to-use
// warm DuckSession in GlobalSessionPool with zero extra network requests.
func (p *SessionPool) DepositFromHealthCheck(proxyURL string, client httpclient.AuroraHttpClient, id bogdanfinn.BrowserIdentity, rawChallenge string, vqd4 string) {
	if rawChallenge == "" || client == nil {
		return
	}
	stack := vqdStack()
	solved, err := GenerateVQDHashWithIdentity(rawChallenge, id, stack)
	if err != nil || solved == "" {
		return
	}
	fe := feVersionCache()
	fe.M.Lock()
	cachedFE := fe.Token
	fe.M.Unlock()

	now := time.Now()
	sess := &DuckSession{
		ID:           "sess_" + RandomHex(8),
		Client:       client,
		ProxyURL:     proxyURL,
		Identity:     id,
		VQDHashToken: solved,
		VQD4Token:    vqd4,
		FEVersion:    cachedFE,
		BundleStack:  stack,
		JourneyID:    RandomHex(16),
		CreatedAt:    now,
		LastUsedAt:   now,
	}
	p.MuPutNew(sess)
}

// MuPutNew inserts a newly pre-warmed session into the pool.
func (p *SessionPool) MuPutNew(sess *DuckSession) {
	if sess == nil || sess.VQDHashToken == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessions) >= maxPoolSize {
		p.sessions = p.sessions[1:]
	}
	p.sessions = append(p.sessions, sess)
}

// PutBack updates the session with the newly chained X-Vqd-Hash-1 challenge from
// the upstream response headers and returns it to the pool if still eligible.
func (p *SessionPool) PutBack(sess *DuckSession, resp *http.Response, wasImage bool) {
	if sess == nil || resp == nil {
		return
	}
	nextChallenge := resp.Header.Get("x-vqd-hash-1")
	if nextChallenge == "" {
		return
	}
	solved, err := GenerateVQDHashWithIdentity(nextChallenge, sess.Identity, sess.BundleStack)
	if err != nil || solved == "" {
		return
	}

	sess.VQDHashToken = solved
	if v4 := resp.Header.Get("x-vqd-4"); v4 != "" {
		sess.VQD4Token = v4
	}
	sess.ChatCount++
	if wasImage {
		sess.ImageCount++
	}
	sess.LastUsedAt = time.Now()

	if !sess.isValid(sess.LastUsedAt, false) {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessions) >= maxPoolSize {
		p.sessions = p.sessions[1:]
	}
	p.sessions = append(p.sessions, sess)
}

// Size returns the number of warm sessions currently in the pool.
func (p *SessionPool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sessions)
}

// ---------- Core Duck.ai Request Functions ----------

func InitXVQD(client httpclient.AuroraHttpClient, proxyUrl string) (string, error) {
	if proxyUrl != "" {
		_ = client.SetProxy(proxyUrl)
	}
	id := bogdanfinn.RandomBrowserIdentity()
	if tc, ok := client.(*bogdanfinn.TlsClient); ok && tc.Identity.UserAgent != "" {
		id = tc.Identity
	}
	fe := feVersionCache()
	fe.M.Lock()
	feFresh := fe.Token != "" && fe.ExpireAt.After(time.Now())
	fe.M.Unlock()
	if !feFresh {
		_ = warmSessionWithIdentity(client, id, nil)
	}
	status, err := postStatusWithIdentity(client, id)
	if err != nil {
		return "", err
	}
	defer status.Body.Close()
	vqdHash := status.Header.Get("x-vqd-hash-1")
	if vqdHash == "" {
		return "", fmt.Errorf("no x-vqd-hash-1 token (status %d)", status.StatusCode)
	}
	return GenerateVQDHashWithIdentity(vqdHash, id, vqdStack())
}

func postStatus(client httpclient.AuroraHttpClient, proxyUrl string) (*http.Response, error) {
	if proxyUrl != "" {
		_ = client.SetProxy(proxyUrl)
	}
	id := bogdanfinn.RandomBrowserIdentity()
	if tc, ok := client.(*bogdanfinn.TlsClient); ok && tc.Identity.UserAgent != "" {
		id = tc.Identity
	}
	return postStatusWithIdentity(client, id)
}

func postStatusWithIdentity(client httpclient.AuroraHttpClient, id bogdanfinn.BrowserIdentity) (*http.Response, error) {
	header := createHeaderWithIdentity(id)
	delete(header, "content-type")
	header.Set("accept", "*/*")
	header.Set("cache-control", "no-store")
	header.Set("x-vqd-accept", "1")
	return client.Request(httpclient.GET, "https://duck.ai/duckchat/v1/status", header, nil, nil)
}

func POSTconversation(client httpclient.AuroraHttpClient, request duckgotypes.ApiRequest, token string, proxyUrl string) (*http.Response, error) {
	if proxyUrl != "" {
		_ = client.SetProxy(proxyUrl)
	}
	return postConversationOnce(client, request, token)
}

func POSTconversationWithSession(sess *DuckSession, request duckgotypes.ApiRequest) (*http.Response, error) {
	bodyJSON, err := json.Marshal(request)
	if err != nil {
		return &http.Response{}, err
	}
	header := createHeaderWithIdentity(sess.Identity)
	header.Set("accept", "text/event-stream")
	header.Set("priority", "u=1, i")
	header.Set("x-ddg-journey-id", sess.JourneyID)
	header.Set("x-fe-signals", CreateFESignalsForTurn(sess.ChatCount))

	feVer := sess.FEVersion
	if feVer == "" {
		feVer, _ = InitFEVersion(sess.Client, "")
	}
	if feVer != "" {
		header.Set("x-fe-version", feVer)
	}
	header.Set("x-vqd-hash-1", sess.VQDHashToken)
	if sess.VQD4Token != "" {
		header.Set("x-vqd-4", sess.VQD4Token)
	}
	return sess.Client.Request(httpclient.POST, "https://duck.ai/duckchat/v1/chat", header, nil, bytes.NewBuffer(bodyJSON))
}

type replayReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *replayReadCloser) Close() error {
	if r.closer != nil {
		return r.closer.Close()
	}
	return nil
}

// PeekAndValidateSSE inspects the first SSE data frame of a 200 OK response
// to verify that Duck.ai is streaming a valid answer and did not emit an inline
// SSE error frame (ERR_RATE_LIMIT / ERR_MODEL_RESTRICTED / empty EOF).
func PeekAndValidateSSE(resp *http.Response) (bool, string) {
	if resp == nil || resp.Body == nil {
		return false, "nil response body"
	}
	var buf bytes.Buffer
	reader := bufio.NewReaderSize(resp.Body, 64*1024)

	for i := 0; i < 16; i++ {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			buf.WriteString(line)
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload == "" || strings.HasPrefix(payload, "[PING]") || strings.HasPrefix(payload, "[CHAT_TITLE") {
				if err != nil {
					break
				}
				continue
			}
			if strings.HasPrefix(payload, "[DONE]") {
				return false, "empty stream ([DONE] on first frame)"
			}
			var frame map[string]interface{}
			if jsonErr := json.Unmarshal([]byte(payload), &frame); jsonErr == nil {
				action, _ := frame["action"].(string)
				if action == "error" || (action != "" && action != "success") {
					errType, _ := frame["type"].(string)
					status, _ := frame["status"].(float64)
					return false, fmt.Sprintf("sse_error action=%s type=%s status=%.0f raw=%s", action, errType, status, payload)
				}
				resp.Body = &replayReadCloser{
					Reader: io.MultiReader(bytes.NewReader(buf.Bytes()), reader),
					closer: resp.Body,
				}
				return true, ""
			}
		}
		if err != nil {
			if err == io.EOF {
				return false, "unexpected EOF before first SSE data frame"
			}
			return false, "stream read error: " + err.Error()
		}
	}

	if buf.Len() > 0 {
		resp.Body = &replayReadCloser{
			Reader: io.MultiReader(bytes.NewReader(buf.Bytes()), reader),
			closer: resp.Body,
		}
		return true, ""
	}
	return false, "no SSE frames received"
}

func Handle_request_error(c *gin.Context, response *http.Response) bool {
	if response.StatusCode != 200 {
		body, _ := io.ReadAll(response.Body)
		var error_response map[string]interface{}
		if err := json.Unmarshal(body, &error_response); err != nil {
			c.JSON(response.StatusCode, gin.H{"error": gin.H{
				"message": "Unknown error",
				"type":    "internal_server_error",
				"param":   nil,
				"code":    "500",
				"details": string(body),
			}})
			return true
		}
		c.JSON(response.StatusCode, gin.H{"error": gin.H{
			"message": error_response["detail"],
			"type":    response.Status,
			"param":   nil,
			"code":    "error",
		}})
		return true
	}
	return false
}

func createHeader() httpclient.AuroraHeaders {
	id := bogdanfinn.BrowserIdentity{
		Major:           bogdanfinn.ChromeMajor,
		UserAgent:       UA,
		SecChUA:         bogdanfinn.ChromeSecChUA,
		SecChUAPlatform: `"Windows"`,
		SecChUAMobile:   "?0",
		AcceptLanguage:  "en-US,en;q=0.9",
	}
	return createHeaderWithIdentity(id)
}

func createHeaderWithIdentity(id bogdanfinn.BrowserIdentity) httpclient.AuroraHeaders {
	if id.UserAgent == "" {
		id.UserAgent = UA
	}
	if id.SecChUA == "" {
		id.SecChUA = bogdanfinn.ChromeSecChUA
	}
	if id.SecChUAPlatform == "" {
		id.SecChUAPlatform = `"Windows"`
	}
	if id.SecChUAMobile == "" {
		id.SecChUAMobile = "?0"
	}
	if id.AcceptLanguage == "" {
		id.AcceptLanguage = "en-US,en;q=0.9"
	}

	header := make(httpclient.AuroraHeaders)
	header.Set("accept-language", id.AcceptLanguage)
	header.Set("content-type", "application/json")
	header.Set("origin", "https://duck.ai")
	header.Set("referer", "https://duck.ai/")
	header.Set("sec-ch-ua", id.SecChUA)
	header.Set("sec-ch-ua-mobile", id.SecChUAMobile)
	header.Set("sec-ch-ua-platform", id.SecChUAPlatform)
	header.Set("sec-fetch-dest", "empty")
	header.Set("sec-fetch-mode", "cors")
	header.Set("sec-fetch-site", "same-origin")
	header.Set("user-agent", id.UserAgent)
	return header
}

func postConversationOnce(client httpclient.AuroraHttpClient, request duckgotypes.ApiRequest, token string) (*http.Response, error) {
	bodyJSON, err := json.Marshal(request)
	if err != nil {
		return &http.Response{}, err
	}
	id := bogdanfinn.RandomBrowserIdentity()
	if tc, ok := client.(*bogdanfinn.TlsClient); ok && tc.Identity.UserAgent != "" {
		id = tc.Identity
	}
	header := createHeaderWithIdentity(id)
	header.Set("accept", "text/event-stream")
	header.Set("priority", "u=1, i")
	header.Set("x-ddg-journey-id", RandomHex(16))
	header.Set("x-fe-signals", CreateFESignals())
	if feVersion, err := InitFEVersion(client, ""); err == nil && feVersion != "" {
		header.Set("x-fe-version", feVersion)
	}
	header.Set("x-vqd-hash-1", token)
	return client.Request(httpclient.POST, "https://duck.ai/duckchat/v1/chat", header, nil, bytes.NewBuffer(bodyJSON))
}

func InitFEVersion(client httpclient.AuroraHttpClient, proxyUrl string) (string, error) {
	fe := feVersionCache()
	fe.M.Lock()
	if fe.Token != "" && fe.ExpireAt.After(time.Now()) {
		tok := fe.Token
		fe.M.Unlock()
		return tok, nil
	}
	fe.M.Unlock()

	if proxyUrl != "" {
		_ = client.SetProxy(proxyUrl)
	}
	if err := warmSession(client); err != nil {
		return "", err
	}
	fe.M.Lock()
	defer fe.M.Unlock()
	return fe.Token, nil
}

func feVersionCache() *XqdgToken {
	if FEVersion == nil {
		FEVersion = &XqdgToken{}
	}
	return FEVersion
}

func warmSession(client httpclient.AuroraHttpClient) error {
	id := bogdanfinn.RandomBrowserIdentity()
	if tc, ok := client.(*bogdanfinn.TlsClient); ok && tc.Identity.UserAgent != "" {
		id = tc.Identity
	}
	return warmSessionWithIdentity(client, id, nil)
}

func warmSessionWithIdentity(client httpclient.AuroraHttpClient, id bogdanfinn.BrowserIdentity, sess *DuckSession) error {
	header := httpclient.AuroraHeaders{
		"accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		"accept-language":           id.AcceptLanguage,
		"priority":                  "u=0, i",
		"sec-ch-ua":                 id.SecChUA,
		"sec-ch-ua-mobile":          id.SecChUAMobile,
		"sec-ch-ua-platform":        id.SecChUAPlatform,
		"sec-fetch-dest":            "document",
		"sec-fetch-mode":            "navigate",
		"sec-fetch-site":            "none",
		"sec-fetch-user":            "?1",
		"upgrade-insecure-requests": "1",
		"user-agent":                id.UserAgent,
	}
	response, err := client.Request(httpclient.GET, "https://duck.ai/", header, nil, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	versionTagMatch := regexp.MustCompile(`data-version-tag="([^"]+)"`).FindSubmatch(body)
	versionShaMatch := regexp.MustCompile(`data-version-sha="([^"]+)"`).FindSubmatch(body)
	if len(versionTagMatch) < 2 || len(versionShaMatch) < 2 {
		return fmt.Errorf("duck.ai version metadata not found (status %d)", response.StatusCode)
	}

	feTok := fmt.Sprintf("%s-%s", versionTagMatch[1], versionShaMatch[1])
	fe := feVersionCache()
	fe.M.Lock()
	fe.Token = feTok
	fe.ExpireAt = time.Now().Add(30 * time.Minute)
	fe.M.Unlock()

	var stackStr string
	if bundle := bundleRe.Find(body); bundle != nil {
		stackStr = fmt.Sprintf("Error\nat l (https://duck.ai/dist/duckai-dist/%s:2:1446307)\nat async https://duck.ai/dist/duckai-dist/%s:2:1294181", bundle, bundle)
		bundleStackMu.Lock()
		bundleStack = stackStr
		bundleStackMu.Unlock()
	} else {
		stackStr = vqdStack()
	}

	if sess != nil {
		sess.FEVersion = feTok
		sess.BundleStack = stackStr
	}
	return nil
}

func CreateFESignals() string {
	return CreateFESignalsForTurn(0)
}

func CreateFESignalsForTurn(turn int) string {
	now := time.Now().UnixMilli()
	impression := 50 + randInt63n(110)
	action := impression + 550 + randInt63n(1450)
	finish := action + 220 + randInt63n(780)
	startChat := finish + 15 + randInt63n(95)
	end := startChat + 5 + randInt63n(20)

	var events []map[string]interface{}
	if turn <= 0 {
		events = []map[string]interface{}{
			{"name": "onboarding_impression", "delta": impression},
			{"name": "action", "delta": action, "trusted": true},
			{"name": "onboarding_finish", "delta": finish},
			{"name": "startNewChat_free", "delta": startChat},
		}
	} else {
		typeDelta := 400 + randInt63n(1600)
		sendDelta := typeDelta + 80 + randInt63n(350)
		end = sendDelta + 10 + randInt63n(30)
		events = []map[string]interface{}{
			{"name": "action", "delta": typeDelta, "trusted": true},
			{"name": "startNewChat_free", "delta": sendDelta},
		}
	}

	payload := map[string]interface{}{
		"start":  now - end,
		"events": events,
		"end":    end,
	}
	body, _ := json.Marshal(payload)
	return base64.StdEncoding.EncodeToString(body)
}

func randInt63n(n int64) int64 {
	if n <= 0 {
		return 0
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return 0
	}
	var v int64
	for _, b := range buf {
		v = v<<8 | int64(b)
	}
	if v < 0 {
		v = -v
	}
	return v % n
}

func RandomHex(byteLength int) string {
	buffer := make([]byte, byteLength)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}

func ResetXVQD() {}

func ReadResponseError(response *http.Response) error {
	var errorResponse map[string]interface{}
	if err := json.NewDecoder(response.Body).Decode(&errorResponse); err == nil {
		if detail, ok := errorResponse["detail"]; ok {
			return fmt.Errorf("%s: %v", response.Status, detail)
		}
		return fmt.Errorf("%s: %v", response.Status, errorResponse)
	}

	body, _ := io.ReadAll(response.Body)
	if len(body) == 0 {
		return fmt.Errorf("%s", response.Status)
	}
	return fmt.Errorf("%s: %s", response.Status, string(body))
}

func ReadResponseText(response *http.Response) string {
	reader := bufio.NewReader(response.Body)
	var previousText strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if len(line) >= 6 {
			payload := strings.TrimSpace(line[6:])
			if !strings.HasPrefix(payload, "[DONE]") {
				var originalResponse duckgotypes.ApiResponse
				if jsonErr := json.Unmarshal([]byte(payload), &originalResponse); jsonErr == nil && originalResponse.Action == "success" {
					previousText.WriteString(originalResponse.Message)
				}
			}
		}
		if err != nil {
			// Preserve any accumulated text even if the connection closed without clean EOF
			break
		}
	}
	return previousText.String()
}

type HandlerStats struct {
	Start        time.Time
	PromptTokens int
	CachedTokens int
	Effort       string
}

type StreamResult struct {
	Text         string
	OutputTokens int
	TTFTMs       int64
	TotalMs      int64
}

func Handler(c *gin.Context, response *http.Response, oldRequest duckgotypes.ApiRequest, stream bool, stats HandlerStats) StreamResult {
	reader := bufio.NewReader(response.Body)
	if stream {
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
	} else {
		c.Header("Content-Type", "application/json; charset=utf-8")
	}

	var previousText strings.Builder
	var firstTokenSet bool
	var ttftMs int64
	var sentStop bool

	for {
		line, err := reader.ReadString('\n')
		if len(line) >= 6 {
			payload := strings.TrimSpace(line[6:])
			if !strings.HasPrefix(payload, "[DONE]") {
				var originalResponse duckgotypes.ApiResponse
				if jsonErr := json.Unmarshal([]byte(payload), &originalResponse); jsonErr == nil {
					if originalResponse.Action != "success" && originalResponse.Action != "" {
						if !(stream && firstTokenSet) && previousText.Len() == 0 {
							c.JSON(500, gin.H{"error": "Error"})
							return StreamResult{}
						}
						break
					}
					if originalResponse.Message != "" {
						previousText.WriteString(originalResponse.Message)
						if !firstTokenSet {
							firstTokenSet = true
							ttftMs = time.Since(stats.Start).Milliseconds()
						}
						if stream {
							translatedResponse := officialtypes.NewChatCompletionChunkWithModel(originalResponse.Message, oldRequest.Model)
							responseString := "data: " + translatedResponse.String() + "\n\n"
							if _, wErr := c.Writer.WriteString(responseString); wErr != nil {
								break
							}
							c.Writer.Flush()
						}
					}
				}
			} else {
				if stream && !sentStop {
					sentStop = true
					finalLine := officialtypes.StopChunkWithModel("stop", oldRequest.Model)
					_, _ = c.Writer.WriteString("data: " + finalLine.String() + "\n\n")
					c.Writer.Flush()
				}
				break
			}
		}
		if err != nil {
			// Never discard accumulated text on non-EOF stream close!
			break
		}
	}

	if stream && firstTokenSet && !sentStop {
		finalLine := officialtypes.StopChunkWithModel("stop", oldRequest.Model)
		_, _ = c.Writer.WriteString("data: " + finalLine.String() + "\n\n")
		c.Writer.Flush()
	}

	fullText := previousText.String()
	outputTokens := util.CountToken(fullText)
	totalMs := time.Since(stats.Start).Milliseconds()

	if stream {
		usageChunk := officialtypes.UsageChunk(
			oldRequest.Model,
			stats.PromptTokens,
			outputTokens,
			stats.CachedTokens,
			ttftMs,
			totalMs,
			stats.Effort,
		)
		_, _ = c.Writer.WriteString("data: " + usageChunk.String() + "\n\n")
		c.Writer.Flush()
	}

	return StreamResult{
		Text:         fullText,
		OutputTokens: outputTokens,
		TTFTMs:       ttftMs,
		TotalMs:      totalMs,
	}
}
