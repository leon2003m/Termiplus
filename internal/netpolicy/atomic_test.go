package netpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// noTempFiles fails if a staging file of writeFileAtomic is left in dir.
func noTempFiles(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileAtomicCreatesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := writeFileAtomic(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "one" {
		t.Fatalf("got %q", got)
	}
	// Other users must be able to read the file, whatever the umask.
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if err := writeFileAtomic(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "two" {
		t.Fatalf("got %q", got)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, want 0644", fi.Mode().Perm())
	}
	noTempFiles(t, dir)
}

func TestWriteFileAtomicFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Missing directory: nothing to stage in.
	if err := writeFileAtomic(filepath.Join(dir, "missing", "f"), []byte("new")); err == nil {
		t.Error("write into a missing directory succeeded")
	}
	// The target is a directory: the final rename fails.
	target := filepath.Join(dir, "d")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("new")); err == nil {
		t.Error("replacing a directory succeeded")
	}
	if got := read(t, path); got != "old" {
		t.Errorf("old file changed: %q", got)
	}
	noTempFiles(t, dir)
}

func TestWriteFilesAtomicPublishesAll(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("old-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFilesAtomic([]fileChange{{a, []byte("new-a")}, {b, []byte("new-b")}}); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "new-a" || read(t, b) != "new-b" {
		t.Errorf("files not replaced: %q %q", read(t, a), read(t, b))
	}
	for _, p := range []string{a, b} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
			t.Errorf("%s mode %v, want 0644", p, fi.Mode().Perm())
		}
	}
	noTempFiles(t, dir)
}

func TestWriteFilesAtomicFailureChangesNothing(t *testing.T) {
	cases := map[string]func(dir string) string{
		"unreadable prior (directory)": func(dir string) string {
			p := filepath.Join(dir, "isdir")
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
			return p
		},
		"missing parent": func(dir string) string { return filepath.Join(dir, "gone", "f") },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a := filepath.Join(dir, "a")
			if err := os.WriteFile(a, []byte("old-a"), 0o644); err != nil {
				t.Fatal(err)
			}
			bad := mk(dir)
			err := writeFilesAtomic([]fileChange{{a, []byte("new-a")}, {bad, []byte("x")}})
			if err == nil {
				t.Fatal("write succeeded")
			}
			if got := read(t, a); got != "old-a" {
				t.Errorf("earlier file changed: %q", got)
			}
			noTempFiles(t, dir)
		})
	}
}

func TestWriteFilesAtomicEmpty(t *testing.T) {
	if err := writeFilesAtomic(nil); err != nil {
		t.Fatal(err)
	}
}

func TestNewStoreRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	for _, c := range [][3]string{{"", p("d"), p("e")}, {p("p"), "", p("e")}, {p("p"), p("d"), ""}} {
		if _, err := NewStore(c[0], c[1], c[2]); err == nil {
			t.Errorf("NewStore(%q) succeeded", c)
		}
	}
	// A policy file that is not JSON must stop start-up, not become empty.
	if err := os.WriteFile(p("bad.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(p("bad.json"), p("d"), p("e")); err == nil {
		t.Error("NewStore accepted a malformed policy file")
	}
	// A policy path that cannot be read as a file.
	if err := os.Mkdir(p("isdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(p("isdir"), p("d"), p("e")); err == nil {
		t.Error("NewStore accepted a directory as policy file")
	}
	// A parent path that is a file cannot be created.
	if err := os.WriteFile(p("file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(p("file/policy.json"), p("d"), p("e")); err == nil {
		t.Error("NewStore accepted a file as parent directory")
	}
}

func TestStoreRendersAnyPortAndSortsRules(t *testing.T) {
	s, dir := newTestStore(t)
	err := s.Put(Policy{
		DNS: []DNSEntry{{Name: "b.internal", IP: "10.0.0.6"}, {Name: "A.internal", IP: "10.0.0.5"}},
		Egress: []EgressRule{
			{CIDR: "10.0.0.6/32", Port: 0, Proto: TCP},
			{CIDR: "10.0.0.5/32", Port: 443, Proto: TCP},
			{CIDR: "10.0.0.5/32", Port: 80, Proto: TCP},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eg := read(t, filepath.Join(dir, "egress.rules"))
	i80, i443, iany := strings.Index(eg, "10.0.0.5/32 80 "), strings.Index(eg, "10.0.0.5/32 443 "), strings.Index(eg, "10.0.0.6/32 any ")
	if i80 < 0 || i443 < 0 || iany < 0 || !(i80 < i443 && i443 < iany) {
		t.Errorf("rules missing or unsorted:\n%s", eg)
	}
	hosts := read(t, filepath.Join(dir, "dnsmasq.hosts"))
	if !strings.Contains(hosts, "10.0.0.5 a.internal") || strings.Index(hosts, "10.0.0.5 a.internal") > strings.Index(hosts, "10.0.0.6 b.internal") {
		t.Errorf("hosts missing, not lower-cased or unsorted:\n%s", hosts)
	}
}
