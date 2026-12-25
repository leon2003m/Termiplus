// Package preview validates the small, untrusted images returned by desktops.
package preview

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
)

const MaxBytes = 256 << 10

// Validate bounds both encoded bytes and decoded dimensions before decoding.
// Only PNG is accepted, never SVG or an arbitrary container Content-Type.
func Validate(data []byte) error {
	if len(data) > MaxBytes || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return fmt.Errorf("invalid preview bytes")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Width > 320 || cfg.Height < 1 || cfg.Height > 320 {
		return fmt.Errorf("invalid preview dimensions")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return fmt.Errorf("invalid preview: %w", err)
	}
	return nil
}

// The screen bounds cover the largest desktop_size a policy may set.
const (
	maxScreenSide   = 2560
	maxScreenPixels = 2560 * 1600
)

// MaxScreenBytes bounds encoded native desktop images before any decode. A busy
// 2560x1600 screen can exceed it: then only the console preview is missing.
const MaxScreenBytes = 8 << 20

// screenBuffer stops the encoder before its output can grow past the limit.
type screenBuffer struct{ bytes.Buffer }

func (b *screenBuffer) Write(p []byte) (int, error) {
	if len(p) > MaxScreenBytes-b.Len() {
		return 0, fmt.Errorf("screen too large")
	}
	return b.Buffer.Write(p)
}

func decodeScreen(data []byte) (image.Image, error) {
	if len(data) > MaxScreenBytes {
		return nil, fmt.Errorf("screen too large")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Width > maxScreenSide || cfg.Height < 1 || cfg.Height > maxScreenSide ||
		cfg.Width*cfg.Height > maxScreenPixels {
		return nil, fmt.Errorf("invalid screen dimensions")
	}
	return png.Decode(bytes.NewReader(data))
}

// Thumbnail scales the native desktop to the console's existing bounded size.
func Thumbnail(data []byte) ([]byte, error) {
	im, err := decodeScreen(data)
	if err != nil {
		return nil, err
	}
	bounds := im.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width > 320 || height > 320 {
		if width >= height {
			height = max(1, height*320/width)
			width = 320
		} else {
			width = max(1, width*320/height)
			height = 320
		}
	}
	thumb := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			thumb.Set(x, y, im.At(bounds.Min.X+x*bounds.Dx()/width, bounds.Min.Y+y*bounds.Dy()/height))
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, thumb); err != nil {
		return nil, err
	}
	if err := Validate(out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// IsBlank reports whether a normalized preview is essentially one black
// screen: at least 99% of its pixels are near black. A desktop that has just
// started and has not painted yet looks like this.
func IsBlank(data []byte) bool {
	im, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return false
	}
	b := im.Bounds()
	dark, total := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := im.At(x, y).RGBA()
			total++
			if r>>8 <= 16 && g>>8 <= 16 && bl>>8 <= 16 {
				dark++
			}
		}
	}
	return total > 0 && dark*100 >= total*99
}
