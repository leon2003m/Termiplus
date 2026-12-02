package gateway

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"termiplus/internal/naming"
)

// FuzzTerminalRedirect feeds Location values from a terminal. Whatever the
// gateway keeps must be a path on the gateway itself: one slash, no
// authority, no control character, no backslash, and under the policy prefix.
func FuzzTerminalRedirect(f *testing.F) {
	const addr = "terminal:8000"
	const prefix = "/p/dev"
	for _, s := range []string{
		"/", "/files/a?b=c#d", "http://terminal:8000/x", "HTTP://TERMINAL:8000", "http://terminal:8000",
		"http://evil.example/", "https://terminal:8000/", "//evil.example", "/\\evil.example",
		"http://user@terminal:8000/", "http://terminal:8000//evil.example", "/\t/evil", "/a\r\nSet-Cookie: x=y",
		"mailto:a@b", "javascript:alert(1)", "http:evil", "?q=1", "x/../..", "", "http://terminal:8000/%2f%2fevil",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		out, ok := terminalRedirect(v, addr, prefix)
		if !ok {
			return
		}
		if strings.HasPrefix(out, "//") || strings.Contains(out, "\\") {
			t.Fatalf("redirect %q -> %q can be read as another host", v, out)
		}
		for i := 0; i < len(out); i++ {
			if out[i] < 0x20 || out[i] == 0x7f {
				t.Fatalf("redirect %q -> %q has a control character", v, out)
			}
		}
		if strings.HasPrefix(out, "/") && !strings.HasPrefix(out, prefix+"/") {
			t.Fatalf("redirect %q -> %q escapes the policy prefix", v, out)
		}
		if i := strings.IndexByte(out, ':'); i >= 0 && !strings.ContainsAny(out[:i], "/?#") {
			t.Fatalf("redirect %q -> %q looks like an absolute URL", v, out)
		}
		h := http.Header{}
		h.Add("Location", v)
		confineLocation(h, addr, prefix)
		if got := h.Get("Location"); got != "" && got != out {
			t.Fatalf("confineLocation kept %q for %q, want %q", got, v, out)
		}
	})
}

// FuzzSplitPolicy checks the /p/<policy>/ path split. An accepted policy name
// is a valid name and the rest is an absolute path.
func FuzzSplitPolicy(f *testing.F) {
	for _, s := range []string{
		"/", "/files", "/p/dev/files", "/p/dev", "/p/", "/p//x", "/p/DEV/x", "/p/../x",
		"/p/dev/../../x", "/p/a%2fb/x", "/p/" + strings.Repeat("a", 25) + "/x", "p/dev", "/p/dev\n/x",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		name, rest, ok := splitPolicy(p)
		if !ok {
			return
		}
		if !naming.PolicyName.MatchString(name) && !(name == "default" && !strings.HasPrefix(p, "/p/")) {
			t.Fatalf("splitPolicy(%q) accepted policy name %q", p, name)
		}
		if !strings.HasPrefix(p, "/p/") {
			if name != "default" || rest != p {
				t.Fatalf("splitPolicy(%q) = %q, %q", p, name, rest)
			}
			return
		}
		if !strings.HasPrefix(rest, "/") || strings.Contains(name, "/") {
			t.Fatalf("splitPolicy(%q) = %q, %q", p, name, rest)
		}
		if pp := policyPrefix(p); pp != "/p/"+name {
			t.Fatalf("policyPrefix(%q) = %q, but the policy is %q", p, pp, name)
		}
	})
}

// FuzzReadClientTextFrame reads WebSocket frames from a client. An accepted
// frame is one unfragmented masked text frame within the size limit and the
// returned payload is exactly the unmasked bytes.
func FuzzReadClientTextFrame(f *testing.F) {
	frame := func(hdr0 byte, payload []byte) []byte {
		mask := []byte{1, 2, 3, 4}
		out := []byte{hdr0, 0x80 | byte(len(payload))}
		out = append(out, mask...)
		for i, b := range payload {
			out = append(out, b^mask[i%4])
		}
		return out
	}
	f.Add(frame(0x81, []byte("hello")))
	f.Add(frame(0x81, nil))
	f.Add(frame(0x01, []byte("x")))                                  // not final
	f.Add(frame(0x82, []byte("x")))                                  // binary
	f.Add(frame(0xc1, []byte("x")))                                  // reserved bit
	f.Add([]byte{0x81, 0x05, 'h', 'e', 'l', 'l', 'o'})               // unmasked
	f.Add([]byte{0x81, 0xff, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 1, 2, 3}) // 64-bit length
	f.Add([]byte{0x81, 0xfe, 0xff, 0xff, 1, 2, 3, 4})                // 16-bit length, no payload
	f.Add([]byte{0x81, 0xfe, 0x00, 0x05, 1, 2, 3, 4, 'a'})           // truncated
	f.Fuzz(func(t *testing.T, data []byte) {
		const max = 1024
		got, err := readClientTextFrame(bytes.NewReader(data), max)
		if err != nil {
			return
		}
		if len(got) > max {
			t.Fatalf("payload of %d bytes passed the %d byte limit", len(got), max)
		}
		if len(data) < 2 || data[0] != 0x81 || data[1]&0x80 == 0 {
			t.Fatalf("frame header % x accepted", data[:min(len(data), 2)])
		}
		off := 2
		if data[1]&0x7f == 126 {
			off = 4
		}
		mask := data[off : off+4]
		for i, b := range got {
			if b != data[off+4+i]^mask[i%4] {
				t.Fatalf("payload byte %d is not the unmasked input", i)
			}
		}
	})
}
