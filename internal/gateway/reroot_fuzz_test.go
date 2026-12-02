package gateway

import (
	"archive/tar"
	"bytes"
	"io"
	"path"
	"strings"
	"testing"
)

type rrEntry struct {
	h    tar.Header
	body string
}

func rrTar(entries ...rrEntry) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.h
		h.Size = int64(len(e.body))
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if tw.WriteHeader(&h) != nil {
			continue
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = io.WriteString(tw, e.body)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

func rrReg(name, body string) rrEntry {
	return rrEntry{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644}, body}
}

// Whatever rerootHomeTar accepts is a valid tar whose names are clean paths
// relative to the home directory, and whose hard links stay relative too.
func FuzzRerootHomeTar(f *testing.F) {
	dir := rrEntry{tar.Header{Name: "user/", Typeflag: tar.TypeDir, Mode: 0o755}, ""}
	seeds := [][]rrEntry{
		{dir, rrReg("user/a", "1"), rrReg("./user/b", "2")},
		{dir, {tar.Header{Name: "user/d/", Typeflag: tar.TypeDir, Mode: 0o755}, ""}, rrReg("user/d/f", "x")},
		{dir, rrReg("user/a", "x"), {tar.Header{Name: "user/h", Typeflag: tar.TypeLink, Linkname: "user/a"}, ""}},
		{dir, {tar.Header{Name: "user/h", Typeflag: tar.TypeLink, Linkname: "user/../../etc/passwd"}, ""}},
		{dir, {tar.Header{Name: "user/h", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}, ""}},
		{dir, {tar.Header{Name: "user/s", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, ""}, rrReg("user/s/passwd", "x")},
		{rrReg("../x", "x")},
		{rrReg("/etc/passwd", "x")},
		{rrReg("user/../x", "x")},
		{rrReg("user//a", "x")},
		{rrReg("user/"+strings.Repeat("a/", 3000)+"f", "x")},
		{{tar.Header{Name: "user/p", Typeflag: tar.TypeReg, PAXRecords: map[string]string{"path": "../../x", "comment": strings.Repeat("y", 1<<16)}}, "x"}},
		{{tar.Header{Name: "user/g", Typeflag: tar.TypeGNUSparse}, ""}},
	}
	for _, s := range seeds {
		f.Add(rrTar(s...))
	}
	f.Add([]byte("not a tar"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		if rerootHomeTar(bytes.NewReader(data), &out) != nil {
			return
		}
		clean := func(kind, name string) {
			if name == "" || name == "." || path.IsAbs(name) || path.Clean(name) != name ||
				name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") ||
				strings.HasSuffix(name, "/") {
				t.Fatalf("unclean %s %q", kind, name)
			}
		}
		tr := tar.NewReader(&out)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatalf("output unreadable: %v", err)
			}
			clean("name", h.Name)
			if h.Typeflag == tar.TypeLink {
				clean("hard link target", h.Linkname)
			}
			if _, err := io.Copy(io.Discard, tr); err != nil {
				t.Fatalf("output body unreadable: %v", err)
			}
		}
	})
}
