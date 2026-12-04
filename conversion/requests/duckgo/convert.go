package duckgo

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	duckgotypes "nexouyaduck/typings/duckgo"
	officialtypes "nexouyaduck/typings/official"
	"encoding/base64"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log"
	"math"
	"math/big"
	"strings"

	"github.com/deepteams/webp"
	"github.com/google/uuid"
)

func capReasoningEffort(model string, effort string) string {
	if model == "tinfoil/gpt-oss-120b" {
		return "low"
	}
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "", "none":
		return "none"
	default:
		return "low"
	}
}

// Current live duck.ai model IDs.
var liveModels = map[string]bool{
	"gpt-5.6-terra":        true,
	"gpt-6-luna":           true,
	"gpt-5.4-mini":         true,
	"gpt-5.6-sol":          true,
	"claude-sonnet-5-5":    true,
	"claude-haiku-4-5":     true,
	"claude-opus-5-5":      true,
	"mistral-small-2603":   true,
	"tinfoil/gpt-oss-120b": true,
	"tinfoil/gemma4-31b":   true,
}

// FreeVerifiedModels are the 6 free anonymous-tier models on duck.ai.
// When a user requests one of these models for text chat, we NEVER switch
// to a different model during rate-limit retries — we keep their exact chosen model!
var FreeVerifiedModels = map[string]bool{
	"gpt-6-luna":           true,
	"gpt-5.4-mini":         true,
	"claude-haiku-4-5":     true,
	"mistral-small-2603":   true,
	"tinfoil/gpt-oss-120b": true,
	"tinfoil/gemma4-31b":   true,
}

// ImageCapableModels lists the verified free duck.ai models that support GenerateImage.
var ImageCapableModels = []string{
	"gpt-6-luna",
	"gpt-5.4-mini",
	"tinfoil/gemma4-31b",
}

// DefaultModel is used when the requested model is unknown or restricted.
const DefaultModel = "gpt-5.4-mini"

// MapRestrictedToFree maps subscription-restricted models (which return 404 ERR_MODEL_RESTRICTED
// on anonymous sessions) to their closest free-tier counterpart.
func MapRestrictedToFree(model string) string {
	switch model {
	case "gpt-5.6-terra", "gpt-5.6-sol":
		return "gpt-6-luna"
	case "claude-sonnet-5-5", "claude-opus-5-5":
		return "claude-haiku-4-5"
	default:
		if FreeVerifiedModels[model] {
			return model
		}
		return DefaultModel
	}
}

// FallbackModels returns the model list for retries:
// - For text chat: locks strictly to the requested free model (only mapping restricted
//   models if ERR_MODEL_RESTRICTED is returned).
// - For image generation: starts with gpt-6-luna (or requested model) and falls back
//   across free image-capable models if tool invocation is throttled.
func FallbackModels(primary string, forImage bool) []string {
	primary = MapModel(primary)
	if forImage {
		if !FreeVerifiedModels[primary] {
			primary = "gpt-6-luna"
		}
		candidates := []string{primary}
		for _, m := range ImageCapableModels {
			if m != primary {
				candidates = append(candidates, m)
			}
		}
		return candidates
	}
	// Text chat: NEVER switch a free verified model to another model!
	if FreeVerifiedModels[primary] {
		return []string{primary}
	}
	// Only if the caller passed a paid/restricted model ID (e.g. gpt-5.6-terra),
	// try it first and fall back to its free equivalent if ERR_MODEL_RESTRICTED occurs.
	return []string{primary, MapRestrictedToFree(primary)}
}

// MapModel maps legacy/aliased model names onto live duck.ai model IDs.
func MapModel(model string) string {
	if model == "" {
		return DefaultModel
	}
	if liveModels[model] {
		return model
	}
	modelLower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(modelLower, "gpt-3.5"),
		strings.HasPrefix(modelLower, "gpt-4o-mini"),
		strings.HasPrefix(modelLower, "gpt-4.1-mini"),
		strings.HasPrefix(modelLower, "o4-mini"):
		return "gpt-5.4-mini"
	case strings.HasPrefix(modelLower, "gpt-4o"),
		strings.HasPrefix(modelLower, "gpt-4-turbo"),
		strings.HasPrefix(modelLower, "gpt-4.1"),
		strings.HasPrefix(modelLower, "gpt-5"):
		return "gpt-5.6-terra"
	case strings.HasPrefix(modelLower, "o1"), strings.HasPrefix(modelLower, "o3"):
		return "gpt-5.6-sol"
	case strings.HasPrefix(modelLower, "gpt-6"):
		return "gpt-6-luna"
	case strings.Contains(modelLower, "haiku"):
		return "claude-haiku-4-5"
	case strings.Contains(modelLower, "opus"):
		return "claude-opus-5-5"
	case strings.Contains(modelLower, "sonnet"), strings.HasPrefix(modelLower, "claude"):
		return "claude-sonnet-5-5"
	case strings.Contains(modelLower, "mistral"), strings.Contains(modelLower, "mixtral"):
		return "mistral-small-2603"
	case strings.Contains(modelLower, "llama"), strings.Contains(modelLower, "gpt-oss"):
		return "tinfoil/gpt-oss-120b"
	case strings.Contains(modelLower, "gemma"):
		return "tinfoil/gemma4-31b"
	default:
		return DefaultModel
	}
}

func ConvertAPIRequest(apiRequest officialtypes.APIRequest) duckgotypes.ApiRequest {
	return ConvertAPIRequestWithOptions(apiRequest, "", false)
}

func ConvertAPIRequestWithOptions(apiRequest officialtypes.APIRequest, reasoningEffort string, webSearch bool) duckgotypes.ApiRequest {
	inputModel := apiRequest.Model
	duckgoRequest := duckgotypes.NewApiRequest(inputModel)
	realModel := MapModel(inputModel)

	duckgoRequest.Model = realModel

	if realModel == "tinfoil/gpt-oss-120b" {
		duckgoRequest.ReasoningEffort = "low"
	} else if reasoningEffort != "" {
		duckgoRequest.ReasoningEffort = capReasoningEffort(realModel, reasoningEffort)
	} else {
		duckgoRequest.ReasoningEffort = "none"
	}

	if webSearch {
		duckgoRequest.Metadata.ToolChoice.WebSearch = true
	}

	for _, message := range apiRequest.Messages {
		role := message.Role
		if role == "system" {
			role = "user"
		}
		if role != "user" && role != "assistant" {
			continue
		}

		parts := extractContentParts(message.Content)
		if len(parts) > 0 {
			duckgoRequest.AddMessageWithParts(role, parts)
		}
	}
	duckgoRequest.DurableStream = newDurableStream()
	return duckgoRequest
}

func RefreshDurableStream(req *duckgotypes.ApiRequest) {
	if req != nil {
		req.DurableStream = newDurableStream()
	}
}

var FileStore func(fileID string) (filename string, mimeType string, data []byte, ok bool)

func extractContentParts(content interface{}) []duckgotypes.ContentPart {
	if content == nil {
		return nil
	}

	if str, ok := content.(string); ok {
		if str == "" {
			return nil
		}
		return []duckgotypes.ContentPart{{Type: "text", Text: str}}
	}

	if arrayContent, ok := content.([]interface{}); ok {
		log.Printf("[DEBUG] extractContentParts: array with %d elements", len(arrayContent))
		var parts []duckgotypes.ContentPart
		for _, element := range arrayContent {
			elementMap, ok := element.(map[string]interface{})
			if !ok {
				continue
			}
			partType, _ := elementMap["type"].(string)
			switch partType {
			case "text":
				if text, ok := elementMap["text"].(string); ok && text != "" {
					parts = append(parts, duckgotypes.ContentPart{Type: "text", Text: text})
				}
			case "image_url":
				if imageURL, ok := elementMap["image_url"].(map[string]interface{}); ok {
					if url, ok := imageURL["url"].(string); ok && url != "" {
						mimeType := "image/png"
						if strings.HasPrefix(url, "data:") {
							if idx := strings.Index(url, ";"); idx > 0 {
								mimeType = url[5:idx]
							}
						}
						if strings.HasPrefix(url, "data:") {
							if b64payload, found := strings.CutPrefix(url, "data:"+mimeType+";base64,"); found {
								if raw, err := base64.StdEncoding.DecodeString(b64payload); err == nil {
									webpData := convertToWebP(raw, mimeType)
									wb64 := base64.StdEncoding.EncodeToString(webpData)
									log.Printf("[DEBUG] image_url: %d bytes %s -> %d bytes webp", len(raw), mimeType, len(webpData))
									parts = append(parts, duckgotypes.ContentPart{
										Type:     "image",
										Image:    "data:image/webp;base64," + wb64,
										MimeType: "image/webp",
									})
									continue
								}
							}
						}
						parts = append(parts, duckgotypes.ContentPart{
							Type:     "image",
							Image:    url,
							MimeType: mimeType,
						})
					}
				}
			case "image":
				if image, ok := elementMap["image"].(string); ok && image != "" {
					mimeType, _ := elementMap["mimeType"].(string)
					if mimeType == "" {
						mimeType = "image/png"
					}
					if !strings.Contains(mimeType, "webp") && strings.HasPrefix(image, "data:") {
						if b64payload, found := strings.CutPrefix(image, "data:"+mimeType+";base64,"); found {
							if raw, err := base64.StdEncoding.DecodeString(b64payload); err == nil {
								webpData := convertToWebP(raw, mimeType)
								wb64 := base64.StdEncoding.EncodeToString(webpData)
								image = "data:image/webp;base64," + wb64
								mimeType = "image/webp"
							}
						}
					}
					parts = append(parts, duckgotypes.ContentPart{
						Type:     "image",
						Image:    image,
						MimeType: mimeType,
					})
				}
			case "input_file":
				if fileID, ok := elementMap["file_id"].(string); ok && fileID != "" {
					log.Printf("[DEBUG] input_file: file_id=%s", fileID)
					if FileStore != nil {
						if filename, mimeType, data, ok := FileStore(fileID); ok {
							log.Printf("[DEBUG] FileStore found: %s %s %d bytes", filename, mimeType, len(data))
							if strings.HasPrefix(mimeType, "image/") {
								webpData := convertToWebP(data, mimeType)
								b64 := base64.StdEncoding.EncodeToString(webpData)
								log.Printf("[DEBUG] Image: %d bytes webp, %d chars b64", len(webpData), len(b64))
								parts = append(parts, duckgotypes.ContentPart{
									Type:     "image",
									Image:    "data:image/webp;base64," + b64,
									MimeType: "image/webp",
								})
							} else {
								fileText := extractTextContent(data, mimeType)
								if len(fileText) > 50000 {
									fileText = fileText[:50000] + "\n...(truncated)"
								}
								parts = append(parts, duckgotypes.ContentPart{
									Type: "text",
									Text: "[File: " + filename + "]\n" + fileText,
								})
							}
							continue
						}
					}
					parts = append(parts, duckgotypes.ContentPart{
						Type: "text",
						Text: "[file:" + fileID + "]",
					})
				}
			}
		}
		return parts
	}

	return nil
}

func extractContent(content interface{}) string {
	parts := extractContentParts(content)
	if parts == nil {
		return ""
	}
	var text strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			text.WriteString(p.Text)
		}
	}
	return text.String()
}

func newDurableStream() duckgotypes.DurableStream {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return duckgotypes.DurableStream{}
	}

	return duckgotypes.DurableStream{
		MessageID:      uuid.NewString(),
		ConversationID: uuid.NewString(),
		PublicKey: duckgotypes.PublicKey{
			Alg:    "RSA-OAEP-256",
			E:      base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
			Ext:    true,
			KeyOps: []string{"encrypt"},
			Kty:    "RSA",
			N:      base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
			Use:    "enc",
		},
	}
}

func convertToWebP(data []byte, mimeType string) []byte {
	var img image.Image
	var err error

	if strings.Contains(mimeType, "jpeg") || strings.Contains(mimeType, "jpg") {
		img, err = jpeg.Decode(bytes.NewReader(data))
	} else if strings.Contains(mimeType, "png") {
		img, err = png.Decode(bytes.NewReader(data))
	}
	if img == nil {
		img, _, err = image.Decode(bytes.NewReader(data))
	}
	if err != nil || img == nil {
		return data
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	maxSize := 1024
	if w > maxSize || h > maxSize {
		ratio := float64(maxSize) / math.Max(float64(w), float64(h))
		newW := int(float64(w) * ratio)
		newH := int(float64(h) * ratio)
		if newW < 1 {
			newW = 1
		}
		if newH < 1 {
			newH = 1
		}
		resized := image.NewRGBA(image.Rect(0, 0, newW, newH))
		for y := 0; y < newH; y++ {
			for x := 0; x < newW; x++ {
				srcX := bounds.Min.X + x*w/newW
				srcY := bounds.Min.Y + y*h/newH
				resized.Set(x, y, img.At(srcX, srcY))
			}
		}
		img = resized
	} else {
		rgba := image.NewRGBA(bounds)
		draw.Draw(rgba, bounds, img, bounds.Min, draw.Src)
		img = rgba
	}

	var buf bytes.Buffer
	if err := webp.Encode(&buf, img, &webp.EncoderOptions{Quality: 88}); err != nil {
		var jpegBuf bytes.Buffer
		jpeg.Encode(&jpegBuf, img, &jpeg.Options{Quality: 92})
		return jpegBuf.Bytes()
	}
	return buf.Bytes()
}

func extractTextContent(data []byte, mimeType string) string {
	text := string(data)
	text = strings.ReplaceAll(text, "\x00", "")
	return text
}
