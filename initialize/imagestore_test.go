package initialize

import (
    "image"
    "image/png"
    "bytes"
    "testing"
)

func TestParseSizeSpec(t *testing.T) {
    cases := []struct{ spec string; w, h, wantW, wantH int }{
        {"512x512", 1402, 1122, 512, 409},
        {"1024x1024", 1402, 1122, 1024, 819},
        {"half", 1000, 600, 500, 300},
        {"", 1402, 1122, 0, 0},
        {"original", 1402, 1122, 0, 0},
        {"800", 1402, 1122, 800, 640},
        {"bogus", 1402, 1122, 0, 0},
    }
    for _, c := range cases {
        w, h := parseSizeSpec(c.spec, c.w, c.h)
        if w != c.wantW || h != c.wantH {
            t.Errorf("parseSizeSpec(%q) = %dx%d, want %dx%d", c.spec, w, h, c.wantW, c.wantH)
        }
    }
}

func TestStoreGetScaleRoundtrip(t *testing.T) {
    src := image.NewRGBA(image.Rect(0, 0, 300, 200))
    var buf bytes.Buffer
    if err := png.Encode(&buf, src); err != nil { t.Fatal(err) }
    id := StoreImage(buf.Bytes(), "image/png", "png")
    if _, ok := GetImage(id); !ok { t.Fatal("stored image not found") }
    scaled := scaleImage(src, 150, 100)
    if b := scaled.Bounds(); b.Dx() != 150 || b.Dy() != 100 {
        t.Fatalf("scaleImage = %dx%d, want 150x100", b.Dx(), b.Dy())
    }
}

func TestTransformImageResize(t *testing.T) {
    src := image.NewRGBA(image.Rect(0, 0, 800, 600))
    var buf bytes.Buffer
    png.Encode(&buf, src)
    out, ct, ext := transformImage(buf.Bytes(), "400x400", "")
    if ct != "image/png" || ext != "png" { t.Fatalf("ct=%s ext=%s", ct, ext) }
    im, _, err := image.Decode(bytes.NewReader(out))
    if err != nil { t.Fatal(err) }
    b := im.Bounds()
    if b.Dx() != 400 || b.Dy() != 300 { t.Fatalf("resized %dx%d, want 400x300", b.Dx(), b.Dy()) }
}
