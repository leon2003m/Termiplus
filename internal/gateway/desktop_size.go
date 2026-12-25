package gateway

import (
	"fmt"
	"regexp"
	"strconv"
)

// defaultDesktopSize is the screen of a desktop policy without desktop_size. It
// is the desktop image's fallback too, so an unpatched or custom image never
// gets coordinates for another screen.
const defaultDesktopSize = "1280x800"

var desktopSizeRe = regexp.MustCompile(`^([1-9][0-9]{2,3})x([1-9][0-9]{2,3})$`)

// parseDesktopSize reads a policy's desktop_size; empty means the default. Both
// sides are even because the desktop recorder's H.264 needs it. The
// desktop image checks the same bounds (image/desktop/patch_desktop_size.py),
// and internal/preview must accept the largest screenshot.
func parseDesktopSize(size string) (width, height int, err error) {
	if size == "" {
		size = defaultDesktopSize
	}
	if m := desktopSizeRe.FindStringSubmatch(size); m != nil {
		width, _ = strconv.Atoi(m[1])
		height, _ = strconv.Atoi(m[2])
		if width >= 1024 && width <= 2560 && height >= 720 && height <= 1600 &&
			width%2 == 0 && height%2 == 0 {
			return width, height, nil
		}
	}
	return 0, 0, fmt.Errorf("desktop_size must look like 1920x1080, width 1024..2560, height 720..1600, both even")
}
