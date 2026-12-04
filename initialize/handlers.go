package initialize

import (
	"bufio"
	duckgoConvert "nexouyaduck/conversion/requests/duckgo"
	"nexouyaduck/internal/duckgo"
	"nexouyaduck/internal/proxys"
	duckgotypes "nexouyaduck/typings/duckgo"
	officialtypes "nexouyaduck/typings/official"
	"nexouyaduck/util"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

type Handler struct {
	proxy *proxys.IProxy
}

func NewHandle(proxy *proxys.IProxy) *Handler {
	duckgoConvert.FileStore = func(fileID string) (string, string, []byte, bool) {
		f, ok := getStoredFile(fileID)
		if !ok {
			return "", "", nil, false
		}
		return f.Filename, f.MimeType, f.Bytes, true
	}
	return &Handler{proxy: proxy}
}

func optionsHandler(c *gin.Context) {
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Access-Control-Allow-Methods", "POST, GET, OPTIONS, DELETE")
	c.Header("Access-Control-Allow-Headers", "*")
	c.JSON(200, gin.H{
		"message": "pong",
	})
}

func (h *Handler) duckduckgo(c *gin.Context) {
	var original_request officialtypes.APIRequest
	err := c.BindJSON(&original_request)
	if err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be proper JSON",
			"type":    "invalid_request_error",
			"param":   nil,
			"code":    err.Error(),
		}})
		return
	}

	effort := original_request.ReasoningEffort
	if effort == "" {
		effort = os.Getenv("CLAUDE_CODE_EFFORT_LEVEL")
		original_request.ReasoningEffort = effort
	}

	inputTokens := util.CountMessagesTokens(original_request.Messages)
	promptHash := util.HashPrompt(messagesText(original_request.Messages))
	cacheCreation, cacheRead := util.RecordCache(promptHash, inputTokens)
	cachedTokens := cacheRead

	translated_request, response, err := h.startDuckDuckGoRequest(original_request)
	if err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	defer response.Body.Close()

	if response.StatusCode != 200 {
		bodyBytes, _ := io.ReadAll(response.Body)
		log.Printf("[DEBUG] DuckDuckGo returned %d: %s", response.StatusCode, string(bodyBytes))
		c.JSON(response.StatusCode, gin.H{"error": gin.H{
			"message": string(bodyBytes),
			"type":    "upstream_error",
			"code":    response.Status,
			"model":   translated_request.Model,
		}})
		return
	}

	start := time.Now()
	stats := duckgo.HandlerStats{
		Start:        start,
		PromptTokens: inputTokens,
		CachedTokens: cachedTokens,
		Effort:       effort,
	}

	setCacheHeaders(c, promptHash, cacheCreation, cacheRead)

	result := duckgo.Handler(c, response, translated_request, original_request.Stream, stats)

	c.Header("X-TTFT-Ms", fmt.Sprintf("%d", result.TTFTMs))
	c.Header("X-Total-Time-Ms", fmt.Sprintf("%d", result.TotalMs))

	if c.Writer.Status() != 200 {
		return
	}
	if !original_request.Stream {
		c.JSON(200, officialtypes.NewChatCompletionFull(
			result.Text,
			translated_request.Model,
			int64(inputTokens),
			int64(result.OutputTokens),
			int64(cachedTokens),
			result.TTFTMs,
			result.TotalMs,
			effort,
		))
	} else {
		c.String(200, "data: [DONE]\n\n")
	}
}

func messagesText(messages []officialtypes.ApiMessage) string {
	var sb strings.Builder
	for _, msg := range messages {
		sb.WriteString(util.MessageText(msg.Content))
		sb.WriteString("\n")
	}
	return sb.String()
}

func setCacheHeaders(c *gin.Context, promptHash string, cacheCreation, cacheRead int) {
	c.Header("X-Cache-Creation-Tokens", fmt.Sprintf("%d", cacheCreation))
	c.Header("X-Cache-Read-Tokens", fmt.Sprintf("%d", cacheRead))
	xCache, age := util.CacheHeaders(promptHash)
	c.Header("X-Cache", xCache)
	if xCache == "HIT" {
		c.Header("Age", fmt.Sprintf("%d", age))
	}
}

func (h *Handler) responses(c *gin.Context) {
	var responseRequest officialtypes.ResponseAPIRequest
	err := c.BindJSON(&responseRequest)
	if err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be proper JSON",
			"type":    "invalid_request_error",
			"param":   nil,
			"code":    err.Error(),
		}})
		return
	}

	effort := responseRequest.ReasoningEffort
	if effort == "" {
		effort = os.Getenv("CLAUDE_CODE_EFFORT_LEVEL")
		responseRequest.ReasoningEffort = effort
	}

	chatRequest := responseRequest.ToChatCompletionRequest()
	chatRequest.ReasoningEffort = effort

	inputTokens := util.CountMessagesTokens(chatRequest.Messages)
	promptHash := util.HashPrompt(messagesText(chatRequest.Messages))
	cacheCreation, cacheRead := util.RecordCache(promptHash, inputTokens)
	cachedTokens := cacheRead

	setCacheHeaders(c, promptHash, cacheCreation, cacheRead)

	translatedRequest, response, err := h.startDuckDuckGoRequest(chatRequest)
	if err != nil {
		c.JSON(500, gin.H{
			"error": err.Error(),
		})
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		c.JSON(response.StatusCode, gin.H{
			"error": duckgo.ReadResponseError(response).Error(),
		})
		return
	}

	setCacheHeaders(c, promptHash, cacheCreation, cacheRead)

	start := time.Now()
	stats := duckgo.HandlerStats{
		Start:        start,
		PromptTokens: inputTokens,
		CachedTokens: cachedTokens,
		Effort:       effort,
	}

	if responseRequest.Stream {
		result := handleResponsesStream(c, response.Body, translatedRequest.Model, stats)
		c.Header("X-TTFT-Ms", fmt.Sprintf("%d", result.ttftMs))
		c.Header("X-Total-Time-Ms", fmt.Sprintf("%d", result.totalMs))
		return
	}

	result := duckgo.Handler(c, response, translatedRequest, false, stats)
	c.Header("X-TTFT-Ms", fmt.Sprintf("%d", result.TTFTMs))
	c.Header("X-Total-Time-Ms", fmt.Sprintf("%d", result.TotalMs))

	c.JSON(http.StatusOK, officialtypes.NewResponseAPIFull(
		result.Text,
		translatedRequest.Model,
		int64(inputTokens),
		int64(result.OutputTokens),
		int64(cachedTokens),
		result.TTFTMs,
		result.TotalMs,
		effort,
	))
}

func (h *Handler) startDuckDuckGoRequest(originalRequest officialtypes.APIRequest) (duckgotypes.ApiRequest, *http.Response, error) {
	reasoningEffort := originalRequest.ReasoningEffort
	webSearch := originalRequest.WebSearch != nil && *originalRequest.WebSearch

	translatedRequest := duckgoConvert.ConvertAPIRequestWithOptions(originalRequest, reasoningEffort, webSearch)

	log.Printf("[DEBUG] DuckDuckGo request: model=%s messages=%d", translatedRequest.Model, len(translatedRequest.Messages))

	response, finalModel, err := h.postDuckChatWithModel(translatedRequest)
	if err != nil {
		return duckgotypes.ApiRequest{}, nil, err
	}
	translatedRequest.Model = finalModel
	return translatedRequest, response, nil
}

var upstreamConc = func() int {
	n := 256
	if v := os.Getenv("UPSTREAM_CONCURRENCY"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 && parsed <= 4096 {
			n = parsed
		}
	}
	return n
}()

var imageConc = func() int {
	n := 64
	if v := os.Getenv("IMAGE_CONCURRENCY"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 && parsed <= 1024 {
			n = parsed
		}
	}
	return n
}()

var upstreamSem = make(chan struct{}, upstreamConc)
var imageSem = make(chan struct{}, imageConc)
var lastWas429 atomic.Bool

func (h *Handler) postDuckChat(request duckgotypes.ApiRequest) (*http.Response, error) {
	resp, _, err := h.postDuckChatWithModel(request)
	return resp, err
}

func (h *Handler) postDuckChatWithModel(request duckgotypes.ApiRequest) (*http.Response, string, error) {
	isImage := request.Metadata.ToolChoice.GenerateImage
	if isImage {
		imageSem <- struct{}{}
		defer func() { <-imageSem }()
	} else {
		upstreamSem <- struct{}{}
		defer func() { <-upstreamSem }()
	}

	resp, usedModel, err := h.duckAttemptsWith(request, false)
	if err == nil && resp != nil && resp.StatusCode == http.StatusOK {
		return resp, usedModel, nil
	}
	if resp != nil {
		resp.Body.Close()
	}

	if SubProxyManager != nil && SubProxyManager.Enabled() {
		SubProxyManager.ForceRefresh()
	}

	log.Printf("[duckgo] primary attempts failed (%v), running direct recovery for model=%s", err, request.Model)
	resp, usedModel, err = h.duckAttemptsWith(request, true)
	return resp, usedModel, err
}

// duckAttemptsWith runs the high-speed multi-layer retry loop:
//  1. Zero-wait Warm VQD Session Pool checkout (chained X-Vqd-Hash-1 tokens, 0ms /status overhead)
//  2. Least-Connections + LRU Multi-Proxy Load Balancer (sing-box + direct SOCKS5/HTTP pool)
//  3. Strict Model Fidelity (locks to user's selected free text model; only switches if paid/restricted)
//  4. First-frame SSE stream validation (catches inline SSE errors on HTTP 200)
func (h *Handler) duckAttemptsWith(request duckgotypes.ApiRequest, forceDirect bool) (*http.Response, string, error) {
	forImage := request.Metadata.ToolChoice.GenerateImage
	fallbackModels := duckgoConvert.FallbackModels(request.Model, forImage)
	modelIdx := 0

	totalProxies := h.proxy.GetIPS()
	attempts := max(6, min(16, totalProxies+4))
	if forceDirect {
		attempts = 4
	}

	var lastErr error
	for i := 0; i < attempts; i++ {
		request.Model = fallbackModels[modelIdx%len(fallbackModels)]
		if request.Model == "tinfoil/gpt-oss-120b" {
			request.ReasoningEffort = "low"
		}
		if i > 0 {
			duckgoConvert.RefreshDurableStream(&request)
		}

		// 1. Checkout an already warm, chained session from GlobalSessionPool (0ms latency!)
		var sess *duckgo.DuckSession
		usedPooled := false
		if i < attempts-1 {
			sess = duckgo.GlobalSessionPool.TryCheckout(forImage, forceDirect, h.proxy.IsActiveAndOK)
			if sess != nil {
				usedPooled = true
			}
		}

		// 2. If no pooled session is available, acquire the least-loaded proxy and create a fresh session
		var acquiredProxy string
		if sess == nil {
			proxyUrl := ""
			if !forceDirect {
				if i >= 4 && i%4 == 0 {
					proxyUrl = ""
				} else {
					proxyUrl = h.proxy.AcquireBestProxy()
					acquiredProxy = proxyUrl
				}
			}

			// Only pace if falling back to the single direct server IP repeatedly after a 429;
			// distinct proxies run with zero artificial sleep!
			if proxyUrl == "" && i > 0 {
				gap := 200 * time.Millisecond
				if lastWas429.Load() {
					gap = 600 * time.Millisecond
				}
				h.proxy.PaceIP("__direct__", gap)
			}

			var err error
			sess, err = duckgo.GlobalSessionPool.CreateSession(proxyUrl)
			if err != nil {
				if acquiredProxy != "" {
					h.proxy.ReleaseProxy(acquiredProxy)
					h.proxy.MarkBad(acquiredProxy, proxyErrCooldown)
				}
				lastErr = err
				log.Printf("[duckgo] attempt %d/%d proxy=%s session init err: %v", i+1, attempts, proxyUrl, err)
				continue
			}
		}

		response, err := duckgo.POSTconversationWithSession(sess, request)
		if acquiredProxy != "" {
			h.proxy.ReleaseProxy(acquiredProxy)
		}
		if err != nil {
			lastErr = err
			if sess.ProxyURL != "" {
				h.proxy.MarkBad(sess.ProxyURL, proxyErrCooldown)
			}
			log.Printf("[duckgo] attempt %d/%d sess=%s proxy=%s chat err: %v", i+1, attempts, sess.ID, sess.ProxyURL, err)
			continue
		}

		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusBadRequest {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			response.Body.Close()
			bodyStr := string(body)
			if strings.Contains(bodyStr, "ERR_MODEL_RESTRICTED") {
				// Only if the model is restricted on anonymous tier (e.g. gpt-5.6-terra),
				// switch to its free equivalent or next fallback.
				if len(fallbackModels) > 1 {
					modelIdx++
				} else {
					request.Model = duckgoConvert.MapRestrictedToFree(request.Model)
					fallbackModels = []string{request.Model}
				}
				duckgo.GlobalSessionPool.PutBack(sess, response, false)
				lastErr = fmt.Errorf("model restricted: %s", bodyStr)
				continue
			}
			lastErr = fmt.Errorf("upstream status %d: %s", response.StatusCode, bodyStr)
			continue
		}

		if response.StatusCode == http.StatusTeapot || response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusForbidden {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			response.Body.Close()
			lastWas429.Store(true)
			if sess.ProxyURL != "" {
				h.proxy.MarkBad(sess.ProxyURL, proxyBlockCooldown)
			}
			if forImage && i >= 1 && len(fallbackModels) > 1 {
				modelIdx++
			}
			lastErr = fmt.Errorf("upstream rate-limited (status %d): %s", response.StatusCode, string(body))
			log.Printf("[duckgo] attempt %d/%d sess=%s (pooled=%v) proxy=%s status=%d model=%s, rotating proxy/session",
				i+1, attempts, sess.ID, usedPooled, sess.ProxyURL, response.StatusCode, request.Model)
			continue
		}

		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			response.Body.Close()
			lastErr = fmt.Errorf("upstream status %d: %s", response.StatusCode, string(body))
			continue
		}

		validSSE, invalidReason := duckgo.PeekAndValidateSSE(response)
		if !validSSE {
			response.Body.Close()
			lastErr = fmt.Errorf("invalid SSE stream: %s", invalidReason)
			log.Printf("[duckgo] attempt %d/%d sess=%s SSE validation failed: %s", i+1, attempts, sess.ID, invalidReason)
			if strings.Contains(invalidReason, "ERR_MODEL_RESTRICTED") {
				if len(fallbackModels) > 1 {
					modelIdx++
				} else {
					request.Model = duckgoConvert.MapRestrictedToFree(request.Model)
					fallbackModels = []string{request.Model}
				}
			} else if forImage && len(fallbackModels) > 1 {
				modelIdx++
			}
			if sess.ProxyURL != "" && (strings.Contains(invalidReason, "418") || strings.Contains(invalidReason, "429") || strings.Contains(invalidReason, "RATE_LIMIT")) {
				h.proxy.MarkBad(sess.ProxyURL, proxyBlockCooldown)
			}
			continue
		}

		lastWas429.Store(false)
		if sess.ProxyURL != "" {
			h.proxy.MarkGood(sess.ProxyURL)
		}
		duckgo.GlobalSessionPool.PutBack(sess, response, forImage)
		return response, request.Model, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("all upstream attempts exhausted")
	}
	return nil, request.Model, lastErr
}

const (
	proxyBlockCooldown = 6 * time.Minute  // 418/429 cooldown per exit IP
	proxyErrCooldown   = 45 * time.Second // transient network/handshake error cooldown
)

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

type responsesStreamResult struct {
	text         string
	outputTokens int
	ttftMs       int64
	totalMs      int64
}

func handleResponsesStream(c *gin.Context, body io.ReadCloser, model string, stats duckgo.HandlerStats) responsesStreamResult {
	defer body.Close()

	reader := bufio.NewReader(body)
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")

	inProgress := officialtypes.NewResponseAPIWithModel("", model)
	inProgress.Status = "in_progress"
	inProgress.Output = []officialtypes.ResponseOutput{}
	inProgress.Usage = officialtypes.ResponseUsage{InputTokens: stats.PromptTokens}

	output := officialtypes.NewResponseOutput("")
	output.Status = "in_progress"
	part := officialtypes.ResponseOutputContent{
		Type:        "output_text",
		Text:        "",
		Annotations: []interface{}{},
	}

	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.created", Sequence: 1, Response: &inProgress})
	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.output_item.added", Sequence: 2, OutputIndex: 0, Item: &output})
	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.content_part.added", Sequence: 3, ItemID: output.ID, OutputIndex: 0, ContentIndex: 0, Part: part})

	var sb strings.Builder
	var firstTokenSet bool
	var ttftMs int64

	for {
		line, err := reader.ReadString('\n')
		if len(line) >= 6 {
			payload := strings.TrimSpace(line[6:])
			if !strings.HasPrefix(payload, "[DONE]") {
				var delta struct {
					Message string `json:"message"`
				}
				if jsonErr := json.Unmarshal([]byte(payload), &delta); jsonErr == nil && delta.Message != "" {
					sb.WriteString(delta.Message)
					if !firstTokenSet {
						firstTokenSet = true
						ttftMs = time.Since(stats.Start).Milliseconds()
					}
					writeRespEvent(c, officialtypes.ResponseStreamEvent{
						Type:         "response.output_text.delta",
						Sequence:     0,
						ItemID:       output.ID,
						OutputIndex:  0,
						ContentIndex: 0,
						Delta:        delta.Message,
					})
				}
			} else {
				break
			}
		}
		if err != nil {
			break
		}
	}

	fullText := sb.String()
	outputTokens := util.CountToken(fullText)
	totalMs := time.Since(stats.Start).Milliseconds()

	donePart := officialtypes.ResponseOutputContent{
		Type:        "output_text",
		Text:        fullText,
		Annotations: []interface{}{},
	}
	completed := officialtypes.NewResponseAPIFull(fullText, model, int64(stats.PromptTokens), int64(outputTokens), int64(stats.CachedTokens), ttftMs, totalMs, stats.Effort)

	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.output_text.done", Sequence: 0, ItemID: output.ID, OutputIndex: 0, ContentIndex: 0, Text: fullText})
	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.content_part.done", Sequence: 0, ItemID: output.ID, OutputIndex: 0, ContentIndex: 0, Part: donePart})
	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.output_item.done", Sequence: 0, OutputIndex: 0, Item: &completed.Output[0]})
	writeRespEvent(c, officialtypes.ResponseStreamEvent{Type: "response.completed", Sequence: 0, Response: &completed})
	c.Writer.Flush()

	return responsesStreamResult{
		text:         fullText,
		outputTokens: outputTokens,
		ttftMs:       ttftMs,
		totalMs:      totalMs,
	}
}

func writeRespEvent(c *gin.Context, event officialtypes.ResponseStreamEvent) {
	c.Writer.WriteString("event: " + event.Type + "\n")
	c.Writer.WriteString("data: " + event.String() + "\n\n")
	c.Writer.Flush()
}

// buildImageData turns raw base64 upstream images into OpenAI ImageData with
// guaranteed hosted download URL and normalized PNG/JPEG output.
func buildImageData(b64 string, revised string, responseFormat string, sizeSpec string, schemeHost string) officialtypes.ImageData {
	out := officialtypes.ImageData{RevisedPrompt: revised}
	raw, err := DecodeBase64Image(b64)
	if err != nil || len(raw) == 0 {
		out.B64JSON = b64
		return out
	}
	data, ct, ext := transformImage(raw, sizeSpec, "")
	encoded := base64.StdEncoding.EncodeToString(data)
	id := StoreImage(data, ct, ext)
	downloadURL := fmt.Sprintf("%s/images/%s.%s", schemeHost, id, ext)

	if responseFormat == "url" {
		out.URL = downloadURL
		return out
	}
	if responseFormat == "b64_json" {
		out.B64JSON = encoded
		return out
	}
	out.B64JSON = encoded
	out.URL = downloadURL
	return out
}

func serveStoredImage(c *gin.Context) {
	id := strings.TrimSuffix(c.Param("id"), filepath.Ext(c.Param("id")))
	e, ok := GetImage(id)
	if !ok {
		c.JSON(404, gin.H{"error": gin.H{
			"message": "Image not found or expired (kept for 6 hours)",
			"type":    "invalid_request_error",
			"code":    "image_not_found",
		}})
		return
	}
	data, ct, ext := transformImage(e.Data, c.Query("size"), c.Query("format"))
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Cache-Control", "public, max-age=21600")
	if c.Query("download") != "" {
		name := strings.TrimSpace(c.DefaultQuery("name", id))
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.%s\"", name, ext))
	}
	c.Data(200, ct, data)
}

func (h *Handler) executeImageRequestWithRetry(baseReq duckgotypes.ApiRequest) (duckgo.ImageResult, error) {
	imageModels := duckgoConvert.FallbackModels(baseReq.Model, true)
	var lastErr error

	for round := 0; round < 4; round++ {
		reqCopy := baseReq
		if round < 3 {
			reqCopy.Model = "gpt-6-luna"
		} else {
			reqCopy.Model = imageModels[round%len(imageModels)]
		}
		reqCopy.Metadata.ToolChoice.GenerateImage = true
		duckgoConvert.RefreshDurableStream(&reqCopy)

		response, err := h.postDuckChat(reqCopy)
		if err != nil {
			lastErr = err
			log.Printf("[image] round %d/4 model=%s postDuckChat err: %v", round+1, reqCopy.Model, err)
			continue
		}

		if response.StatusCode != 200 {
			lastErr = duckgo.ReadResponseError(response)
			response.Body.Close()
			log.Printf("[image] round %d/4 model=%s non-200: %v", round+1, reqCopy.Model, lastErr)
			continue
		}

		result := duckgo.ReadImageResponse(response)
		response.Body.Close()

		if len(result.Images) > 0 {
			hasMaster := false
			for _, img := range result.Images {
				if img.Data != nil && img.Data.Status == "success" {
					hasMaster = true
					break
				}
			}
			if hasMaster || round == 3 {
				return result, nil
			}
			log.Printf("[image] round %d/4 model=%s only received partial preview frame, retrying for definitive 2K master render...", round+1, reqCopy.Model)
			lastErr = fmt.Errorf("upstream returned partial image, waiting for master render")
			continue
		}
		lastErr = fmt.Errorf("upstream stream completed without image payload (model=%s, text=%q)", reqCopy.Model, truncateStr(result.Text, 80))
		log.Printf("[image] round %d/4 %v — retrying with next session/model", round+1, lastErr)
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("no images were generated after 4 attempts")
	}
	return duckgo.ImageResult{}, lastErr
}

func (h *Handler) imageGenerations(c *gin.Context) {
	var req officialtypes.ImageGenerationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be proper JSON",
			"type":    "invalid_request_error",
			"param":   nil,
			"code":    err.Error(),
		}})
		return
	}

	if req.Prompt == "" {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "prompt is required",
			"type":    "invalid_request_error",
			"param":   "prompt",
			"code":    "missing_prompt",
		}})
		return
	}

	if req.N == 0 {
		req.N = 1
	}

	model := req.Model
	if model == "" {
		model = "gpt-6-luna"
	}

	chatReq := officialtypes.APIRequest{
		Model: model,
		Messages: []officialtypes.ApiMessage{
			{Role: "user", Content: req.Prompt},
		},
		Stream: false,
	}

	translatedRequest := duckgoConvert.ConvertAPIRequestWithOptions(chatReq, req.ReasoningEffort, false)
	translatedRequest.Metadata.ToolChoice.GenerateImage = true

	result, err := h.executeImageRequestWithRetry(translatedRequest)
	if err != nil || len(result.Images) == 0 {
		errMsg := "No images were generated"
		if err != nil {
			errMsg = err.Error()
		}
		c.JSON(500, gin.H{"error": gin.H{
			"message": errMsg,
			"type":    "internal_server_error",
			"code":    "image_generation_failed",
		}})
		return
	}

	imageData := make([]officialtypes.ImageData, 0, len(result.Images))
	for _, img := range result.Images {
		b64 := img.Result
		if b64 == "" && img.Data != nil {
			b64 = img.Data.B64Image
		}
		if b64 == "" {
			continue
		}
		imageData = append(imageData, buildImageData(b64, result.Text, req.ResponseFormat, req.Size, schemeHost(c)))
	}

	c.JSON(200, officialtypes.ImageGenerationResponse{
		Created: time.Now().Unix(),
		Data:    imageData,
	})
}

func (h *Handler) imageEdits(c *gin.Context) {
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		var req officialtypes.ImageEditRequest
		if jsonErr := c.ShouldBindJSON(&req); jsonErr != nil {
			c.JSON(400, gin.H{"error": gin.H{
				"message": "Request must be multipart form or proper JSON",
				"type":    "invalid_request_error",
				"param":   nil,
				"code":    err.Error(),
			}})
			return
		}
		h.handleImageEditJSON(c, req)
		return
	}

	prompt := c.Request.FormValue("prompt")
	if prompt == "" {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "prompt is required",
			"type":    "invalid_request_error",
			"param":   "prompt",
			"code":    "missing_prompt",
		}})
		return
	}

	model := c.Request.FormValue("model")
	if model == "" {
		model = "gpt-6-luna"
	}

	file, _, err := c.Request.FormFile("image")
	if err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "image file is required",
			"type":    "invalid_request_error",
			"param":   "image",
			"code":    "missing_image",
		}})
		return
	}
	defer file.Close()

	imageBytes, err := io.ReadAll(file)
	if err != nil {
		c.JSON(500, gin.H{"error": gin.H{
			"message": "Failed to read image file",
			"type":    "internal_server_error",
			"code":    err.Error(),
		}})
		return
	}

	imageB64 := base64.StdEncoding.EncodeToString(imageBytes)
	h.doImageEdit(c, prompt, model, imageB64, "", c.Request.FormValue("response_format"), c.Request.FormValue("size"))
}

func (h *Handler) handleImageEditJSON(c *gin.Context, req officialtypes.ImageEditRequest) {
	if req.Prompt == "" {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "prompt is required",
			"type":    "invalid_request_error",
			"param":   "prompt",
			"code":    "missing_prompt",
		}})
		return
	}

	if req.Image == "" {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "image is required",
			"type":    "invalid_request_error",
			"param":   "image",
			"code":    "missing_image",
		}})
		return
	}

	model := req.Model
	if model == "" {
		model = "gpt-6-luna"
	}

	h.doImageEdit(c, req.Prompt, model, req.Image, req.ReasoningEffort, req.ResponseFormat, req.Size)
}

func (h *Handler) doImageEdit(c *gin.Context, prompt string, model string, imageB64 string, reasoningEffort string, responseFormat string, sizeSpec string) {
	cleanPrompt := strings.TrimSpace(prompt)
	if !strings.Contains(cleanPrompt, "[IMAGE_EDIT_SYSTEM_DIRECTIVE:") {
		cleanPrompt = fmt.Sprintf("%s\n\n[IMAGE_EDIT_SYSTEM_DIRECTIVE: You are performing a surgical inpainting/edit on the provided source image.\n1. PRESERVE ORIGINAL SCENE: Strictly retain 100%% of all existing subjects, anatomy, clothing, background environment, lighting, perspective, and fine textures from the source image. Do NOT recreate, regenerate, or replace the scene from scratch.\n2. SURGICAL MODIFICATION: Apply ONLY the exact requested change: \"%s\". Absolutely do NOT add any unrequested characters, animals, objects, or text, and do not alter unaffected areas.\n3. SEAMLESS BLENDING: Blend the modified region with the original photo at 2K ultra-high resolution with matching shadows, natural reflections, and razor-sharp clarity.]", cleanPrompt, prompt)
	}
	editPrompt := cleanPrompt

	var msgContent interface{} = editPrompt
	if imageB64 != "" {
		dataURL := imageB64
		if !strings.HasPrefix(dataURL, "data:") {
			dataURL = "data:image/jpeg;base64," + imageB64
		}
		msgContent = []interface{}{
			map[string]interface{}{"type": "text", "text": editPrompt},
			map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": dataURL}},
		}
	}

	chatReq := officialtypes.APIRequest{
		Model: model,
		Messages: []officialtypes.ApiMessage{
			{Role: "user", Content: msgContent},
		},
		Stream: false,
	}

	translatedRequest := duckgoConvert.ConvertAPIRequestWithOptions(chatReq, reasoningEffort, false)
	translatedRequest.Metadata.ToolChoice.GenerateImage = true

	result, err := h.executeImageRequestWithRetry(translatedRequest)
	if err != nil || len(result.Images) == 0 {
		errMsg := "No images were generated"
		if err != nil {
			errMsg = err.Error()
		}
		c.JSON(500, gin.H{"error": gin.H{
			"message": errMsg,
			"type":    "internal_server_error",
			"code":    "image_edit_failed",
		}})
		return
	}

	imageData := make([]officialtypes.ImageData, 0, len(result.Images))
	for _, img := range result.Images {
		b64 := img.Result
		if b64 == "" && img.Data != nil {
			b64 = img.Data.B64Image
		}
		if b64 == "" {
			continue
		}
		imageData = append(imageData, buildImageData(b64, result.Text, responseFormat, sizeSpec, schemeHost(c)))
	}

	c.JSON(200, officialtypes.ImageGenerationResponse{
		Created: time.Now().Unix(),
		Data:    imageData,
	})
}

func (h *Handler) engines(c *gin.Context) {
	models, statusCode, err := fetchDuckDuckGoModels(h.proxy.GetProxyIP())
	if err != nil {
		c.JSON(statusCode, gin.H{"error": gin.H{
			"message": err.Error(),
			"type":    "upstream_error",
			"code":    "models_fetch_failed",
		}})
		return
	}

	c.JSON(http.StatusOK, models)
}

func schemeHost(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	host := c.GetHeader("X-Forwarded-Host")
	if host == "" {
		host = c.Request.Host
	}
	return scheme + "://" + host
}
