package netpolicy

import (
	"os"
	"path/filepath"
	"testing"
)

func noAtomicTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if len(e.Name()) >= 5 && e.Name()[:5] == ".tmp-" {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileAtomicHappyPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.json")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("content %q", b)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, want 0644", fi.Mode().Perm())
	}
	noAtomicTemps(t, dir)
}

func TestWriteFileAtomicFailures(t *testing.T) {
	t.Run("missing parent dir", func(t *testing.T) {
		if err := writeFileAtomic(filepath.Join(t.TempDir(), "nope", "f"), []byte("x")); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("read-only dir", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		dir := t.TempDir()
		p := filepath.Join(dir, "f")
		if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)
		if err := writeFileAtomic(p, []byte("new")); err == nil {
			t.Fatal("want error")
		}
		if b, _ := os.ReadFile(p); string(b) != "old" {
			t.Fatalf("target changed: %q", b)
		}
		os.Chmod(dir, 0o700)
		noAtomicTemps(t, dir)
	})
	t.Run("rename fails onto directory", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "target")
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "keep"), []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(p, []byte("new")); err == nil {
			t.Fatal("want error")
		}
		if b, _ := os.ReadFile(filepath.Join(p, "keep")); string(b) != "k" {
			t.Fatal("target dir changed")
		}
		noAtomicTemps(t, dir)
	})
}
