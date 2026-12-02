package mcp

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIdentityStoreSubjectsSorted(t *testing.T) {
	s, err := OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Subjects(); len(got) != 0 {
		t.Fatalf("empty store: %v", got)
	}
	for _, p := range [][2]string{{"sub-c", "owui-c"}, {"sub-a", "owui-a"}, {"sub-b", "owui-b"}} {
		if err := s.Record(p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.Subjects(); !reflect.DeepEqual(got, []string{"sub-a", "sub-b", "sub-c"}) {
		t.Fatalf("got %v", got)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.json")
	if err := writeFileAtomic(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "two" {
		t.Fatalf("got %q, %v", data, err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
	// A missing directory fails without creating anything.
	if err := writeFileAtomic(filepath.Join(dir, "missing", "f"), []byte("x")); err == nil {
		t.Fatal("write into a missing directory must fail")
	}
	// A directory in the way of the rename fails and leaves no temp file.
	blocked := filepath.Join(dir, "blocked")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(blocked, []byte("x")); err == nil {
		t.Fatal("rename over a non-empty directory must fail")
	}
	entries, _ = os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "f.json" && e.Name() != "blocked" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestDesktopPreviewRequest(t *testing.T) {
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	g := newRecordingGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(img.Bytes())
	})
	b := NewGatewayBackend(g.URL, "", "ck", "")
	resp, err := b.DesktopPreview(context.Background(), Principal{UserID: "alice"}, "s 1")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(data, img.Bytes()) {
		t.Fatal("body changed")
	}
	r := g.last(t)
	if r.Method != http.MethodGet || r.Path != "/control/v1/preview/s%201" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	assertControlHeaders(t, r, "ck", "alice")
}

func TestDesktopPreviewRefusesHostileIDs(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, ``))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	for _, id := range []string{"", "../x", "a/b", "a?b", "a#b", "%2e"} {
		if _, err := b.DesktopPreview(context.Background(), Principal{UserID: "alice"}, id); err == nil {
			t.Fatalf("id %q must be refused", id)
		}
	}
	if len(g.requests()) != 0 {
		t.Fatal("hostile id reached the gateway")
	}
}

func TestDesktopPreviewTransportErrorHidesAddress(t *testing.T) {
	addr := closedAddr(t)
	_, err := NewGatewayBackend("http://"+addr, "", "ck", "").DesktopPreview(context.Background(), Principal{UserID: "a"}, "s1")
	if err == nil {
		t.Fatal("want an error")
	}
	assertNoInternalAddress(t, "preview", clientError("preview", "a", err), addr)
}
