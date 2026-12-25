package preview

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestValidate(t *testing.T) {
	for _, size := range []image.Point{{320, 200}, {321, 200}, {320, 321}, {1, 1}} {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, size.X, size.Y))); err != nil {
			t.Fatal(err)
		}
		valid := size.X <= 320 && size.Y <= 320
		if err := Validate(b.Bytes()); (err == nil) != valid {
			t.Fatalf("%v: %v", size, err)
		}
		if err := Validate(b.Bytes()[:len(b.Bytes())-5]); err == nil {
			t.Fatal("accepted truncated PNG")
		}
	}
	for _, data := range [][]byte{nil, []byte("<svg/>"), bytes.Repeat([]byte{'x'}, MaxBytes+1), []byte("\x89PNG\r\n\x1a\n")} {
		if err := Validate(data); err == nil {
			t.Fatal("accepted invalid bytes")
		}
	}
}

func TestNativeScreenAndThumbnail(t *testing.T) {
	for _, size := range []image.Point{{1280, 800}, {1920, 1080}, {2560, 1600}, {800, 1280}, {1, 2560}, {2561, 1}, {2560, 1601}} {
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, size.X, size.Y))); err != nil {
			t.Fatal(err)
		}
		raw := append(encoded.Bytes(), []byte("<script>bad</script>")...)
		thumb, err := Thumbnail(raw)
		if size.X > 2560 || size.X*size.Y > 2560*1600 {
			if err == nil {
				t.Fatal("oversized dimensions accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(thumb, []byte("<script>")) {
			t.Fatal("trailing data retained")
		}
		if err := Validate(thumb); err != nil {
			t.Fatal(err)
		}
		cfg, _ := png.DecodeConfig(bytes.NewReader(thumb))
		if size.X == 1280 && (cfg.Width != 320 || cfg.Height != 200) {
			t.Fatalf("wrong aspect ratio: %v", cfg)
		}
	}
	for _, invalid := range [][]byte{[]byte("<html>"), bytes.Repeat([]byte{0}, MaxScreenBytes+1), nil} {
		if _, err := Thumbnail(invalid); err == nil {
			t.Fatal("invalid thumbnail accepted")
		}
	}
}

func TestScreenEncodingStopsAtByteLimit(t *testing.T) {
	var out screenBuffer
	if _, err := out.Write(make([]byte, MaxScreenBytes-1)); err != nil {
		t.Fatal(err)
	}
	if n, err := out.Write([]byte{1, 2}); err == nil || n != 0 || out.Len() != MaxScreenBytes-1 {
		t.Fatal("oversized encoded chunk was retained")
	}
	if _, err := out.Write([]byte{1}); err != nil || out.Len() != MaxScreenBytes {
		t.Fatal("exact byte limit rejected")
	}
	if n, err := out.Write([]byte{1}); err == nil || n != 0 || out.Len() != MaxScreenBytes {
		t.Fatal("encoder exceeded the byte limit")
	}
}

func TestIsBlank(t *testing.T) {
	enc := func(im image.Image) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, im); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	black := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for i := 3; i < len(black.Pix); i += 4 {
		black.Pix[i] = 255
	}
	if !IsBlank(enc(black)) {
		t.Fatal("black frame not blank")
	}
	painted := image.NewRGBA(image.Rect(0, 0, 100, 100))
	copy(painted.Pix, black.Pix)
	for y := 90; y < 100; y++ { // a taskbar over 10% of the screen
		for x := 0; x < 100; x++ {
			painted.Set(x, y, color.RGBA{200, 200, 200, 255})
		}
	}
	if IsBlank(enc(painted)) {
		t.Fatal("painted frame is blank")
	}
	if IsBlank([]byte("junk")) {
		t.Fatal("invalid data is blank")
	}
}
