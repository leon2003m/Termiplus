package netpolicy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failRename replaces the rename seam. It fails every rename whose target is
// in failOn. Other renames use os.Rename.
func failRename(t *testing.T, failOn ...string) {
	t.Helper()
	orig := rename
	t.Cleanup(func() { rename = orig })
	rename = func(oldpath, newpath string) error {
		for _, f := range failOn {
			if newpath == f {
				return errors.New("injected rename failure")
			}
		}
		return os.Rename(oldpath, newpath)
	}
}

func noTemps(t *testing.T, dir string) {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}
}

func triple(dir string) []fileChange {
	return []fileChange{
		{path: filepath.Join(dir, "a"), data: []byte("new-a")},
		{path: filepath.Join(dir, "b"), data: []byte("new-b")},
		{path: filepath.Join(dir, "c"), data: []byte("new-c")},
	}
}

func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWriteFilesAtomicSuccess(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a"), "old-a") // mode 0600 before
	changes := triple(dir)
	if err := writeFilesAtomic(changes); err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		if got := read(t, c.path); got != string(c.data) {
			t.Fatalf("%s = %q", c.path, got)
		}
		fi, err := os.Stat(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode = %v, want 0644", c.path, fi.Mode().Perm())
		}
	}
	noTemps(t, dir)
}

func TestWriteFilesAtomicStagingFailures(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string) []fileChange
		wantErr string
	}{
		{
			name: "prior file unreadable (target is a directory)",
			setup: func(t *testing.T, dir string) []fileChange {
				if err := os.Mkdir(filepath.Join(dir, "c"), 0o755); err != nil {
					t.Fatal(err)
				}
				return triple(dir)
			},
			wantErr: "read prior",
		},
		{
			name: "prior file unreadable (mode 000)",
			setup: func(t *testing.T, dir string) []fileChange {
				p := filepath.Join(dir, "b")
				mustWrite(t, p, "old-b")
				if err := os.Chmod(p, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
				if f, err := os.Open(p); err == nil {
					f.Close()
					t.Skip("file stays readable (running as root)")
				}
				return triple(dir)
			},
			wantErr: "read prior",
		},
		{
			name: "missing directory",
			setup: func(t *testing.T, dir string) []fileChange {
				ch := triple(dir)
				ch[2].path = filepath.Join(dir, "gone", "c")
				return ch
			},
			wantErr: "stage",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "a"), "old-a")
			changes := tc.setup(t, dir)
			err := writeFilesAtomic(changes)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if got := read(t, filepath.Join(dir, "a")); got != "old-a" {
				t.Fatalf("a changed: %q", got)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "b")); err == nil && string(b) == "new-b" {
				t.Fatal("b was published")
			}
			noTemps(t, dir)
		})
	}
}

func TestWriteFilesAtomicRollbackOnRenameFailure(t *testing.T) {
	for _, failIdx := range []int{1, 2} {
		name := map[int]string{1: "second", 2: "third"}[failIdx]
		t.Run(name+" rename fails", func(t *testing.T) {
			dir := t.TempDir()
			changes := triple(dir)
			// a existed before; b existed before; c did not.
			mustWrite(t, changes[0].path, "old-a")
			mustWrite(t, changes[1].path, "old-b")
			failRename(t, changes[failIdx].path)

			err := writeFilesAtomic(changes)
			if err == nil || !strings.Contains(err.Error(), "previous files restored") {
				t.Fatalf("err = %v", err)
			}
			if got := read(t, changes[0].path); got != "old-a" {
				t.Fatalf("a = %q", got)
			}
			if got := read(t, changes[1].path); got != "old-b" {
				t.Fatalf("b = %q", got)
			}
			if _, err := os.Stat(changes[2].path); !os.IsNotExist(err) {
				t.Fatalf("c should not exist: %v", err)
			}
			noTemps(t, dir)
		})
	}
}

// A file that did not exist before is removed again, even when it was the
// first file published.
func TestWriteFilesAtomicRollbackRemovesNewFiles(t *testing.T) {
	dir := t.TempDir()
	changes := triple(dir)
	failRename(t, changes[2].path)
	err := writeFilesAtomic(changes)
	if err == nil || !strings.Contains(err.Error(), "previous files restored") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range changes {
		if _, err := os.Stat(c.path); !os.IsNotExist(err) {
			t.Fatalf("%s should not exist: %v", c.path, err)
		}
	}
	noTemps(t, dir)
}

func TestWriteFilesAtomicRollbackIncomplete(t *testing.T) {
	dir := t.TempDir()
	changes := triple(dir)
	mustWrite(t, changes[0].path, "old-a")
	// Fail the publish of c. Rollback of a restores through writeFileAtomic,
	// which renames to a too. Let the first rename to a pass, then fail it.
	orig := rename
	t.Cleanup(func() { rename = orig })
	aCalls := 0
	rename = func(o, n string) error {
		if n == changes[2].path {
			return errors.New("injected publish failure")
		}
		if n == changes[0].path {
			aCalls++
			if aCalls > 1 {
				return errors.New("injected rollback failure")
			}
		}
		return os.Rename(o, n)
	}
	err := writeFilesAtomic(changes)
	if err == nil || !strings.Contains(err.Error(), "rollback incomplete") || strings.Contains(err.Error(), "<nil>") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "previous files restored") {
		t.Fatalf("error claims restore: %v", err)
	}
	noTemps(t, dir)
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	mustWrite(t, p, "old")
	if err := writeFileAtomic(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "new" {
		t.Fatalf("got %q", got)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	noTemps(t, dir)

	if err := writeFileAtomic(filepath.Join(dir, "gone", "f"), []byte("x")); err == nil {
		t.Fatal("write into missing directory succeeded")
	}

	// Rename failure: old bytes stay, temp is removed.
	failRename(t, p)
	if err := writeFileAtomic(p, []byte("newer")); err == nil {
		t.Fatal("expected rename failure")
	}
	if got := read(t, p); got != "new" {
		t.Fatalf("got %q", got)
	}
	noTemps(t, dir)
}

// A failed publish through Put leaves s.current and every file unchanged.
func TestStorePutPublishFailureChangesNothing(t *testing.T) {
	s, dir := newTestStore(t)
	initial := Policy{
		DNS:    []DNSEntry{{Name: "before.internal", IP: "10.0.0.5"}},
		Egress: []EgressRule{{CIDR: "10.0.0.5/32", Port: 5432, Proto: TCP}},
	}
	if err := s.Put(initial); err != nil {
		t.Fatal(err)
	}
	paths := []string{s.dnsPath, s.egressPath, s.policyPath}
	before := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		before[p] = b
	}
	beforeCur := s.Get()

	failRename(t, s.policyPath) // last file fails, two are rolled back
	next := Policy{
		DNS:    []DNSEntry{{Name: "after.internal", IP: "10.0.0.6"}},
		Egress: []EgressRule{{CIDR: "10.0.0.6/32", Port: 5432, Proto: TCP}},
	}
	err := s.Put(next)
	if err == nil || !strings.Contains(err.Error(), "previous files restored") {
		t.Fatalf("err = %v", err)
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, before[p]) {
			t.Fatalf("%s changed: %q", p, b)
		}
	}
	got := s.Get()
	if len(got.DNS) != 1 || got.DNS[0] != beforeCur.DNS[0] || got.Egress[0] != beforeCur.Egress[0] {
		t.Fatalf("current changed: %+v", got)
	}
	noTemps(t, dir)
}
