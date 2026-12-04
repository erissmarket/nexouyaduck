package initialize

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/deepteams/webp"
)

// imageEntry is one stored generated image available for download.
type imageEntry struct {
	Data        []byte
	ContentType string
	Ext         string
	Created     time.Time
}

// imageStore keeps generated images in memory so clients can download them
// via stable URLs (GET /images/:id) with optional size/format conversion.
type imageStore struct {
	mu      sync.RWMutex
	items   map[string]imageEntry
	order   []string
	maxKeep int
	ttl     time.Duration
}

var images = &imageStore{
	items:   map[string]imageEntry{},
	maxKeep: 500,
	ttl:     6 * time.Hour,
}

var imgCounter uint64
var imgCounterMu sync.Mutex

func nextImageID() string {
	imgCounterMu.Lock()
	defer imgCounterMu.Unlock()
	imgCounter++
	return fmt.Sprintf("img_%d_%s", time.Now().UnixMilli(), strconv.FormatUint(imgCounter, 36))
}

// DecodeBase64Image Robustly decodes base64 image strings even if they have
// data:image/...;base64, prefixes, whitespace/newlines, or URL-safe base64 encoding.
func DecodeBase64Image(b64 string) ([]byte, error) {
	s := strings.TrimSpace(b64)
	if strings.HasPrefix(s, "data:") {
		if comma := strings.Index(s, ","); comma >= 0 {
			s = s[comma+1:]
		}
	}
	s = strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "").Replace(s)
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil && len(raw) > 0 {
		return raw, nil
	}
	if raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil && len(raw) > 0 {
		return raw, nil
	}
	if raw, err := base64.URLEncoding.DecodeString(s); err == nil && len(raw) > 0 {
		return raw, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// StoreImage keeps image bytes and returns its public id (without extension).
func StoreImage(data []byte, contentType, ext string) string {
	if contentType == "" {
		contentType = "image/png"
	}
	if ext == "" {
		ext = "png"
	}
	id := nextImageID()
	images.mu.Lock()
	defer images.mu.Unlock()
	images.items[id] = imageEntry{Data: data, ContentType: contentType, Ext: ext, Created: time.Now()}
	images.order = append(images.order, id)

	now := time.Now()
	kept := images.order[:0]
	for _, key := range images.order {
		e, ok := images.items[key]
		if !ok {
			continue
		}
		if now.Sub(e.Created) > images.ttl {
			delete(images.items, key)
			continue
		}
		kept = append(kept, key)
	}
	images.order = kept
	for len(images.order) > images.maxKeep {
		oldest := images.order[0]
		delete(images.items, oldest)
		images.order = images.order[1:]
	}
	return id
}

// GetImage returns a copy-safe entry.
func GetImage(id string) (imageEntry, bool) {
	images.mu.RLock()
	defer images.mu.RUnlock()
	e, ok := images.items[id]
	return e, ok
}

func parseSizeSpec(spec string, origW, origH int) (int, int) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	switch spec {
	case "", "original", "auto":
		return 0, 0
	case "half":
		return origW / 2, origH / 2
	}
	if parts := strings.SplitN(spec, "x", 2); len(parts) == 2 {
		w, err1 := strconv.Atoi(parts[0])
		h, err2 := strconv.Atoi(parts[1])
		if err1 == nil && err2 == nil && w > 0 && h > 0 {
			scale := minF(minF(float64(w)/float64(origW), float64(h)/float64(origH)), 1.0)
			return int(float64(origW) * scale), int(float64(origH) * scale)
		}
		return 0, 0
	}
	if w, err := strconv.Atoi(spec); err == nil && w > 0 {
		scale := minF(float64(w)/float64(origW), 1.0)
		return int(float64(origW) * scale), int(float64(origH) * scale)
	}
	return 0, 0
}

func scaleImage(src image.Image, w, h int) image.Image {
	if w <= 0 || h <= 0 {
		return src
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sw, sh := b.Dx(), b.Dy()
	for y := 0; y < h; y++ {
		sy0 := y * sh / h
		sy1 := (y + 1) * sh / h
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < w; x++ {
			sx0 := x * sw / w
			sx1 := (x + 1) * sw / w
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var rs, gs, bs, as, n uint32
			for yy := sy0; yy < sy1 && yy < sh; yy++ {
				for xx := sx0; xx < sx1 && xx < sw; xx++ {
					r, g, bl, a := src.At(b.Min.X+xx, b.Min.Y+yy).RGBA()
					rs += r >> 8
					gs += g >> 8
					bs += bl >> 8
					as += a >> 8
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			dst.SetRGBA(x, y, RGBA8(uint8(rs/n), uint8(gs/n), uint8(bs/n), uint8(as/n)))
		}
	}
	return dst
}

func RGBA8(r, g, b, a uint8) color.RGBA { return color.RGBA{r, g, b, a} }

// decodeAnyImage decodes PNG, JPEG, or WebP image bytes.
func decodeAnyImage(in []byte) (image.Image, string, error) {
	if src, fmtName, err := image.Decode(bytes.NewReader(in)); err == nil && src != nil {
		return src, fmtName, nil
	}
	if src, err := webp.Decode(bytes.NewReader(in)); err == nil && src != nil {
		return src, "webp", nil
	}
	return nil, "", fmt.Errorf("unsupported image format")
}

// transformImage applies optional size scaling and format conversion.
// Supports PNG, JPEG, and WebP natively.
func transformImage(in []byte, sizeSpec, format string) ([]byte, string, string) {
	format = strings.ToLower(strings.TrimSpace(format))

	src, srcFormat, err := decodeAnyImage(in)
	if err != nil {
		return in, "image/png", "png"
	}
	b := src.Bounds()
	origW, origH := b.Dx(), b.Dy()

	srcCT := "image/png"
	srcExt := "png"
	switch srcFormat {
	case "jpeg", "jpg":
		srcCT = "image/jpeg"
		srcExt = "jpg"
	case "png":
		srcCT = "image/png"
		srcExt = "png"
	case "webp":
		srcCT = "image/png"
		srcExt = "png"
	}

	out := src
	resized := false
	if w, h := parseSizeSpec(sizeSpec, origW, origH); w > 0 && h > 0 && (w != origW || h != origH) {
		out = scaleImage(src, w, h)
		resized = true
	}

	switch format {
	case "jpeg", "jpg":
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 92}); err != nil {
			log.Printf("[imagestore] jpeg encode failed: %v", err)
			return in, srcCT, srcExt
		}
		return buf.Bytes(), "image/jpeg", "jpg"
	case "png":
		var buf bytes.Buffer
		if err := png.Encode(&buf, out); err != nil {
			log.Printf("[imagestore] png encode failed: %v", err)
			return in, srcCT, srcExt
		}
		return buf.Bytes(), "image/png", "png"
	case "", "webp":
		// If source was already PNG or JPEG and not resized, return original bytes lossless!
		if !resized && (srcFormat == "png" || srcFormat == "jpeg" || srcFormat == "jpg") {
			return in, srcCT, srcExt
		}
		// If resized or source was raw WebP, encode as standard PNG for universal compatibility
		var buf bytes.Buffer
		if err := png.Encode(&buf, out); err != nil {
			return in, srcCT, srcExt
		}
		return buf.Bytes(), "image/png", "png"
	default:
		return in, srcCT, srcExt
	}
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
