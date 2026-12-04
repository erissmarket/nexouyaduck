package initialize

import (
	"bytes"
	"nexouyaduck/httpclient"
	"nexouyaduck/httpclient/bogdanfinn"
	"nexouyaduck/internal/duckgo"
	officialtypes "nexouyaduck/typings/official"
	"nexouyaduck/util"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type FileObject struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	Bytes     int    `json:"bytes"`
	CreatedAt int64  `json:"created_at"`
	Filename  string `json:"filename"`
	Purpose   string `json:"purpose"`
}

type TranscriptionResponse struct {
	Text string `json:"text"`
}

type StoredFile struct {
	ID       string
	Filename string
	Bytes    []byte
	MimeType string
	Created  int64
}

var (
	fileStorage   = make(map[string]*StoredFile)
	fileStorageMu sync.RWMutex
)

func getStoredFile(fileID string) (*StoredFile, bool) {
	fileStorageMu.RLock()
	defer fileStorageMu.RUnlock()
	f, ok := fileStorage[fileID]
	return f, ok
}

func putStoredFile(fileID string, f *StoredFile) {
	fileStorageMu.Lock()
	defer fileStorageMu.Unlock()
	// Evict files older than 12 hours if map exceeds 200 items
	if len(fileStorage) > 200 {
		cutoff := time.Now().Unix() - 12*3600
		for k, v := range fileStorage {
			if v.Created < cutoff {
				delete(fileStorage, k)
			}
		}
	}
	fileStorage[fileID] = f
}

func (h *Handler) filesUpload(c *gin.Context) {
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be multipart/form-data",
			"type":    "invalid_request_error",
			"code":    err.Error(),
		}})
		return
	}

	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "file is required",
			"type":    "invalid_request_error",
			"param":   "file",
			"code":    "missing_file",
		}})
		return
	}
	defer file.Close()

	purpose := c.Request.FormValue("purpose")
	if purpose == "" {
		purpose = "assistants"
	}

	fileBytes, err := io.ReadAll(file)
	if err != nil {
		c.JSON(500, gin.H{"error": gin.H{
			"message": "Failed to read file",
			"type":    "internal_server_error",
			"code":    err.Error(),
		}})
		return
	}

	fileID := fmt.Sprintf("file-%d", time.Now().UnixNano())

	mimeType := header.Header.Get("Content-Type")
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = detectMimeType(header.Filename)
	}

	putStoredFile(fileID, &StoredFile{
		ID:       fileID,
		Filename: header.Filename,
		Bytes:    fileBytes,
		MimeType: mimeType,
		Created:  time.Now().Unix(),
	})

	c.JSON(200, FileObject{
		ID:        fileID,
		Object:    "file",
		Bytes:     len(fileBytes),
		CreatedAt: time.Now().Unix(),
		Filename:  header.Filename,
		Purpose:   purpose,
	})
}

func (h *Handler) filesList(c *gin.Context) {
	fileStorageMu.RLock()
	files := make([]FileObject, 0, len(fileStorage))
	for _, f := range fileStorage {
		files = append(files, FileObject{
			ID:        f.ID,
			Object:    "file",
			Bytes:     len(f.Bytes),
			CreatedAt: f.Created,
			Filename:  f.Filename,
			Purpose:   "assistants",
		})
	}
	fileStorageMu.RUnlock()
	c.JSON(200, gin.H{
		"object": "list",
		"data":   files,
	})
}

func (h *Handler) filesGet(c *gin.Context) {
	fileID := c.Param("file_id")
	f, ok := getStoredFile(fileID)
	if !ok {
		c.JSON(404, gin.H{"error": gin.H{
			"message": "File not found",
			"type":    "not_found_error",
			"code":    "file_not_found",
		}})
		return
	}
	c.JSON(200, FileObject{
		ID:        f.ID,
		Object:    "file",
		Bytes:     len(f.Bytes),
		CreatedAt: f.Created,
		Filename:  f.Filename,
		Purpose:   "assistants",
	})
}

func (h *Handler) filesDelete(c *gin.Context) {
	fileID := c.Param("file_id")
	fileStorageMu.Lock()
	_, ok := fileStorage[fileID]
	if ok {
		delete(fileStorage, fileID)
	}
	fileStorageMu.Unlock()
	if !ok {
		c.JSON(404, gin.H{"error": gin.H{
			"message": "File not found",
			"type":    "not_found_error",
			"code":    "file_not_found",
		}})
		return
	}
	c.JSON(200, gin.H{
		"id":      fileID,
		"object":  "file",
		"deleted": true,
	})
}

func (h *Handler) filesContent(c *gin.Context) {
	fileID := c.Param("file_id")
	f, ok := getStoredFile(fileID)
	if !ok {
		c.JSON(404, gin.H{"error": gin.H{
			"message": "File not found",
			"type":    "not_found_error",
			"code":    "file_not_found",
		}})
		return
	}
	c.Header("Content-Type", f.MimeType)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", f.Filename))
	c.Data(200, f.MimeType, f.Bytes)
}

func (h *Handler) audioTranscriptions(c *gin.Context) {
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be multipart/form-data",
			"type":    "invalid_request_error",
			"code":    err.Error(),
		}})
		return
	}

	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "file is required",
			"type":    "invalid_request_error",
			"param":   "file",
			"code":    "missing_file",
		}})
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(file)
	if err != nil {
		c.JSON(500, gin.H{"error": gin.H{
			"message": "Failed to read audio file",
			"type":    "internal_server_error",
			"code":    err.Error(),
		}})
		return
	}

	contentType := header.Header.Get("Content-Type")
	if contentType == "" || contentType == "application/octet-stream" {
		contentType = detectAudioMimeType(header.Filename)
	}

	text, err := h.callDictation(audioBytes, contentType)
	if err != nil {
		c.JSON(500, gin.H{"error": gin.H{
			"message": "Transcription failed",
			"type":    "internal_server_error",
			"code":    err.Error(),
		}})
		return
	}

	c.JSON(200, TranscriptionResponse{
		Text: text,
	})
}

func (h *Handler) callDictation(audioBytes []byte, contentType string) (string, error) {
	maxRetries := 4
	for i := 0; i <= maxRetries; i++ {
		proxyUrl := h.proxy.GetProxyIP()
		id := bogdanfinn.RandomBrowserIdentity()
		client := bogdanfinn.NewStdClientWithIdentity(id)
		if proxyUrl != "" {
			client.SetProxy(proxyUrl)
		}

		token, err := duckgo.InitXVQD(client, proxyUrl)
		if err != nil {
			h.proxy.MarkBad(proxyUrl, proxyErrCooldown)
			continue
		}

		header := make(httpclient.AuroraHeaders)
		header.Set("Content-Type", contentType)
		header.Set("accept", "application/json")
		header.Set("origin", "https://duck.ai")
		header.Set("referer", "https://duck.ai/")
		header.Set("user-agent", id.UserAgent)
		header.Set("x-vqd-hash-1", token)
		header.Set("x-ddg-journey-id", duckgo.RandomHex(16))
		header.Set("x-fe-signals", duckgo.CreateFESignals())

		if feVersion, err := duckgo.InitFEVersion(client, ""); err == nil && feVersion != "" {
			header.Set("x-fe-version", feVersion)
		}

		log.Printf("[DEBUG] Dictation attempt %d: %d bytes, contentType=%s", i+1, len(audioBytes), contentType)
		resp, err := client.Request(httpclient.POST, "https://duck.ai/duckchat/v1/dictation", header, nil, bytes.NewReader(audioBytes))
		if err != nil {
			h.proxy.MarkBad(proxyUrl, proxyErrCooldown)
			continue
		}

		if resp.StatusCode == 418 || resp.StatusCode == 429 {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			log.Printf("[DEBUG] Dictation retry body: %s", string(body))
			h.proxy.MarkBad(proxyUrl, proxyBlockCooldown)
			continue
		}

		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return "", fmt.Errorf("dictation returned %d: %s", resp.StatusCode, string(body))
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return "", fmt.Errorf("failed to read dictation response: %w", err)
		}

		var result map[string]interface{}
		if err := json.Unmarshal(body, &result); err != nil {
			text := strings.TrimSpace(string(body))
			if text != "" {
				return text, nil
			}
			return "", fmt.Errorf("empty dictation response")
		}

		for _, key := range []string{"text", "transcription", "result", "content"} {
			if val, ok := result[key]; ok {
				if s, ok := val.(string); ok && s != "" {
					return s, nil
				}
			}
		}

		return string(body), nil
	}

	return "", fmt.Errorf("dictation failed after %d retries", maxRetries)
}

func (h *Handler) chatWithFiles(c *gin.Context) {
	var req struct {
		officialtypes.APIRequest
		FileIDs []string `json:"file_ids,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": gin.H{
			"message": "Request must be proper JSON",
			"type":    "invalid_request_error",
			"code":    err.Error(),
		}})
		return
	}

	if len(req.FileIDs) > 0 {
		for _, fileID := range req.FileIDs {
			f, ok := getStoredFile(fileID)
			if !ok {
				c.JSON(400, gin.H{"error": gin.H{
					"message": fmt.Sprintf("File %s not found", fileID),
					"type":    "invalid_request_error",
					"code":    "file_not_found",
				}})
				return
			}
			if len(req.Messages) > 0 {
				lastIdx := len(req.Messages) - 1
				fileContext := fmt.Sprintf("\n\n[Attached file: %s]\n%s", f.Filename, string(f.Bytes))
				if strContent, ok := req.Messages[lastIdx].Content.(string); ok {
					req.Messages[lastIdx].Content = strContent + fileContext
				}
			}
		}
	}

	effort := req.ReasoningEffort
	if effort == "" {
		effort = os.Getenv("CLAUDE_CODE_EFFORT_LEVEL")
		req.ReasoningEffort = effort
	}

	inputTokens := util.CountMessagesTokens(req.Messages)
	promptHash := util.HashPrompt(messagesText(req.Messages))
	cacheCreation, cacheRead := util.RecordCache(promptHash, inputTokens)
	cachedTokens := cacheRead

	translated_request, response, err := h.startDuckDuckGoRequest(req.APIRequest)
	if err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	defer response.Body.Close()

	if duckgo.Handle_request_error(c, response) {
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

	result := duckgo.Handler(c, response, translated_request, req.Stream, stats)

	c.Header("X-TTFT-Ms", fmt.Sprintf("%d", result.TTFTMs))
	c.Header("X-Total-Time-Ms", fmt.Sprintf("%d", result.TotalMs))

	if c.Writer.Status() != 200 {
		return
	}
	if !req.Stream {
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

func detectMimeType(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".pdf":
		return "application/pdf"
	case ".txt":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".md":
		return "text/markdown"
	case ".html", ".htm":
		return "text/html"
	case ".xml":
		return "text/xml"
	case ".py":
		return "text/x-python"
	case ".js":
		return "application/javascript"
	case ".ts":
		return "application/typescript"
	case ".go":
		return "text/x-go"
	case ".java":
		return "text/x-java"
	case ".c":
		return "text/x-c"
	case ".cpp":
		return "text/x-c++"
	case ".rs":
		return "text/x-rust"
	case ".rb":
		return "text/x-ruby"
	case ".yaml", ".yml":
		return "text/yaml"
	case ".toml":
		return "text/x-toml"
	case ".sql":
		return "text/x-sql"
	case ".sh":
		return "text/x-sh"
	case ".doc", ".docx":
		return "application/msword"
	case ".xls", ".xlsx":
		return "application/vnd.ms-excel"
	case ".ppt", ".pptx":
		return "application/vnd.ms-powerpoint"
	case ".zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}

func detectAudioMimeType(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".ogg":
		return "audio/ogg"
	case ".webm":
		return "audio/webm"
	case ".m4a":
		return "audio/mp4"
	case ".flac":
		return "audio/flac"
	case ".opus":
		return "audio/opus"
	case ".aac":
		return "audio/aac"
	default:
		return "audio/webm"
	}
}
