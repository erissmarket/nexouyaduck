package duckgo

import (
	"log"
	"bufio"
	duckgotypes "nexouyaduck/typings/duckgo"
	"encoding/json"
	"net/http"
	"strings"
)

// ImageResult holds the extracted image data from the SSE stream
type ImageResult struct {
	Text   string
	Images []duckgotypes.ImagePart
}

// ReadImageResponse reads the SSE response and extracts both text and image parts.
// Handles trailing lines without '\n' on EOF and preserves any captured image even
// if the proxy or HTTP/2 connection resets after sending the image payload.
func ReadImageResponse(response *http.Response) ImageResult {
	if response == nil || response.Body == nil {
		return ImageResult{}
	}
	// Allocate 2MB buffer to safely read large 2K/master base64 SSE lines without truncation
	reader := bufio.NewReaderSize(response.Body, 2*1024*1024)
	var textBuilder strings.Builder
	var bestImage *duckgotypes.ImagePart
	var bestLen int
	var legacyImages []duckgotypes.ImagePart

	processLine := func(rawLine string) (done bool) {
		rawLine = strings.TrimSpace(rawLine)
		if !strings.HasPrefix(rawLine, "data:") {
			return false
		}
		line := strings.TrimSpace(strings.TrimPrefix(rawLine, "data:"))
		if line == "" || strings.HasPrefix(line, "[PING]") || strings.HasPrefix(line, "[CHAT_TITLE") {
			return false
		}
		if strings.HasPrefix(line, "[DONE]") {
			return true
		}

var apiResp duckgotypes.ApiResponse
		if err := json.Unmarshal([]byte(line), &apiResp); err != nil {
			return false
		}
		imgData := apiResp.GetImageData()
		imgStatus := ""
		imgLen := 0
		if imgData != nil {
			imgStatus = imgData.Status
			imgLen = len(imgData.B64Image)
		}
		log.Printf("[IMAGE_FRAME] action=%s role=%s tool=%s hasData=%v status=%s b64Len=%d parts=%d",
			apiResp.Action, apiResp.Role, apiResp.ToolName, apiResp.Data != nil, imgStatus, imgLen, len(apiResp.Parts))
		if apiResp.Action != "success" && apiResp.Action != "" {
			return false
		}

		if apiResp.Message != "" {
			textBuilder.WriteString(apiResp.Message)
		}

		for _, part := range apiResp.Parts {
			if part.Type == "generated-image" || part.Type == "image" {
				p := part
				legacyImages = append(legacyImages, p)
			}
		}

		if apiResp.Data != nil {
			if imgData := apiResp.GetImageData(); imgData != nil && imgData.B64Image != "" {
				candidate := duckgotypes.ImagePart{
					Type:   "generated-image",
					Result: imgData.B64Image,
					Format: imgData.Format,
					Width:  imgData.Width,
					Height: imgData.Height,
					Data:   imgData,
				}
				curLen := len(imgData.B64Image)
				if imgData.Status == "success" {
					if bestImage == nil || bestImage.Data == nil || bestImage.Data.Status != "success" || curLen >= bestLen {
						bestImage = &candidate
						bestLen = curLen
					}
				} else if imgData.Status != "partial" {
					if bestImage == nil || (bestImage.Data != nil && bestImage.Data.Status != "success" && curLen > bestLen) {
						bestImage = &candidate
						bestLen = curLen
					}
				} else {
					if bestImage == nil {
						bestImage = &candidate
						bestLen = curLen
					}
				}
			}
		}
		return false
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			if processLine(line) {
				break
			}
		}
		if err != nil {
			// Even on non-EOF stream close (e.g. proxy TCP reset after [DONE]),
			// NEVER discard bestImage or legacyImages already received!
			break
		}
	}

	var images []duckgotypes.ImagePart
	if bestImage != nil {
		images = append(images, *bestImage)
	} else if len(legacyImages) > 0 {
		images = append(images, legacyImages[len(legacyImages)-1])
	}

	return ImageResult{
		Text:   textBuilder.String(),
		Images: images,
	}
}
