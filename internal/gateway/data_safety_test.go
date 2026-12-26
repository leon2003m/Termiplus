package gateway

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termiplus/internal/naming"
)

// Tests that no fault between Docker and the backup store loses a home.

type safetyHome struct {
	*harness
	vol, ctr string
}

// safetyHarness has one running workspace of alice, with backups, home removal
// and the admin API. The home holds notes.txt.
func safetyHarness(t *testing.T, maxBytes int64) *safetyHome {
	t.Helper()
	adminOpt, _ := withAdmin(t)
	backups := withBackups(t, 5, true)
	h := newHarness(t, func(o *harnessOpts) {
		adminOpt(o)
		admin := o.gateway
		backups(o)
		inner := o.gateway
		o.gateway = func(c *Config) {
			admin(c)
			inner(c)
			c.ExportMaxBytes = maxBytes
		}
	})
	s := &safetyHome{h, naming.Volume("alice", "default"), naming.Container("alice", "default")}
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
		t.Fatalf("start: %d %s", code, b)
	}
	h.docker.mu.Lock()
	h.docker.files[s.vol] = map[string]string{"notes.txt": "new"}
	h.docker.rawTar = map[string][]byte{}
	h.docker.mu.Unlock()
	return s
}

func (s *safetyHome) setRaw(raw []byte, abort bool) {
	s.docker.mu.Lock()
	defer s.docker.mu.Unlock()
	s.docker.rawTar[s.vol], s.docker.abortTar = raw, abort
}

func (s *safetyHome) stored(t *testing.T) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(s.g.cfg.BackupDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.Contains(p, "/settings/") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func (s *safetyHome) homeKept(t *testing.T, what string) {
	t.Helper()
	s.docker.mu.Lock()
	defer s.docker.mu.Unlock()
	if s.docker.volumes[s.vol] == nil || s.docker.files[s.vol]["notes.txt"] != "new" {
		t.Errorf("%s: the home was lost or changed: %v", what, s.docker.files[s.vol])
	}
}

type tarEntry struct {
	h    tar.Header
	body string
}

func file(name, body string) tarEntry {
	return tarEntry{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body}
}

func rawTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range append([]tarEntry{{h: tar.Header{Name: "user/", Typeflag: tar.TypeDir, Mode: 0o755}}}, entries...) {
		if err := tw.WriteHeader(&e.h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sparseEntry is a PAX 0.1 sparse member with one data byte and the given
// logical size, without an end marker. Go's writer does not make these.
func sparseEntry(t *testing.T, name string, size int64) []byte {
	t.Helper()
	records := ""
	for _, kv := range []string{"GNU.sparse.major=0", "GNU.sparse.minor=1", fmt.Sprintf("GNU.sparse.size=%d", size), "GNU.sparse.numblocks=1", "GNU.sparse.map=0,1"} {
		n := len(kv) + 3
		for len(fmt.Sprintf("%d %s\n", n, kv)) != n {
			n++
		}
		records += fmt.Sprintf("%d %s\n", n, kv)
	}
	raw := rawTar(t, file("pax", records), file(name, "x"))[512:]
	raw = raw[:len(raw)-1024]
	raw[156] = tar.TypeXHeader
	copy(raw[148:156], "        ")
	sum := 0
	for _, b := range raw[:512] {
		sum += int(b)
	}
	copy(raw[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return raw
}

// Docker answers 200 and the archive then breaks off: nothing may be stored,
// nothing deleted, and a download must fail visibly.
func TestTruncatedArchiveIsNeverABackup(t *testing.T) {
	full := rawTar(t, file("user/a", strings.Repeat("a", 3000)), file("user/notes.txt", "new"))
	boundary := 512 + 512 + 3072 // the directory and the whole first file
	cases := []struct {
		name  string
		raw   []byte
		abort bool
	}{
		{"empty", nil, false},
		{"mid-member", full[:2000], false},
		{"boundary", full[:boundary], false},
		{"boundary, one zero block", append(bytes.Clone(full[:boundary]), make([]byte, 512)...), false},
		{"boundary, connection lost", full[:boundary], true},
		{"complete but connection lost", full, true},
	}
	for _, maxBytes := range []int64{0, 1 << 20} {
		for _, c := range cases {
			t.Run(fmt.Sprintf("%s, cap %d", c.name, maxBytes), func(t *testing.T) {
				s := safetyHarness(t, maxBytes)
				s.setRaw(c.raw, c.abort)
				for _, path := range []string{"workspaces/default/home/snapshots", "sessions/" + s.ctr + "/wipe-home", "user/archive"} {
					if code, body := s.control(t, http.MethodPost, path, testControlKey, "alice", ""); code < 400 {
						t.Errorf("%s: %d %s", path, code, body)
					}
					if files := s.stored(t); len(files) != 0 {
						t.Fatalf("%s stored %v", path, files)
					}
					s.homeKept(t, path)
				}
				req, _ := http.NewRequest(http.MethodGet, s.gw.URL+"/admin/homes/default/archive", nil)
				req.Header.Set("X-Admin-Key", testAdminKey)
				req.Header.Set("X-User-Id", "alice")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return // aborted before the first byte
				}
				defer resp.Body.Close()
				if _, err := io.ReadAll(resp.Body); err == nil && resp.StatusCode == http.StatusOK {
					t.Error("the cut download ended like a complete one")
				}
			})
		}
	}
}

// A backup that a restore would refuse is refused when it is taken, with the
// path, and the home stays. A plain download is not affected.
func TestUnrestorableHomeIsNotBackedUp(t *testing.T) {
	link := tarEntry{h: tar.Header{Name: "user/link", Typeflag: tar.TypeSymlink, Linkname: "/etc", Mode: 0o777}}
	for name, c := range map[string]struct {
		raw  []byte
		path string
	}{
		"fifo":                    {rawTar(t, file("user/a", "1"), tarEntry{h: tar.Header{Name: "user/pipe", Typeflag: tar.TypeFifo}}), "user/pipe"},
		"device":                  {rawTar(t, tarEntry{h: tar.Header{Name: "user/dev", Typeflag: tar.TypeChar}}), "user/dev"},
		"backslash":               {rawTar(t, file(`user/a\b`, "1")), `user/a\\b`},
		"hard link to symlink":    {rawTar(t, link, tarEntry{h: tar.Header{Name: "user/hard", Typeflag: tar.TypeLink, Linkname: "user/link"}}), "user/hard"},
		"hard link below symlink": {rawTar(t, link, tarEntry{h: tar.Header{Name: "user/hard", Typeflag: tar.TypeLink, Linkname: "user/link/x"}}), "user/hard"},
	} {
		t.Run(name, func(t *testing.T) {
			s := safetyHarness(t, 0)
			s.setRaw(c.raw, false)
			for path, want := range map[string]int{
				"workspaces/default/home/snapshots": http.StatusUnprocessableEntity,
				"sessions/" + s.ctr + "/wipe-home":  http.StatusConflict,
				"user/archive":                      http.StatusBadGateway,
			} {
				code, body := s.control(t, http.MethodPost, path, testControlKey, "alice", "")
				var e struct{ Detail string }
				_ = json.Unmarshal([]byte(body), &e)
				if code != want || !strings.Contains(e.Detail, c.path) {
					t.Errorf("%s: %d %s, want %d and the path", path, code, body, want)
				}
				s.homeKept(t, path)
			}
			if files := s.stored(t); len(files) != 0 {
				t.Errorf("stored %v", files)
			}
			if code, b := s.homes(t, http.MethodGet, "default/archive", "alice", nil); code != http.StatusOK || !bytes.Equal(b, c.raw) {
				t.Errorf("plain download: %d, %d bytes, want %d", code, len(b), len(c.raw))
			}
		})
	}
}

// Without a configured cap a backup still has the limit of a restore, counted
// with sparse holes. A sparse file below it makes the round trip.
func TestBackupSizeMatchesRestore(t *testing.T) {
	s := safetyHarness(t, 0)
	s.setRaw(append(sparseEntry(t, "user/huge", defaultSnapshotStreamMax+1), make([]byte, 1024)...), false)
	if code, body := s.control(t, http.MethodPost, "workspaces/default/home/snapshots", testControlKey, "alice", ""); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize snapshot: %d %s", code, body)
	}
	if code, body := s.control(t, http.MethodPost, "sessions/"+s.ctr+"/wipe-home", testControlKey, "alice", ""); code != http.StatusConflict || !strings.Contains(body, "larger than") {
		t.Fatalf("oversize wipe: %d %s", code, body)
	}
	s.homeKept(t, "oversize")
	if files := s.stored(t); len(files) != 0 {
		t.Fatalf("stored %v", files)
	}

	s.setRaw(append(sparseEntry(t, "user/small", 4096), make([]byte, 1024)...), false)
	code, body := s.control(t, http.MethodPost, "workspaces/default/home/snapshots", testControlKey, "alice", "")
	var b Backup
	if err := json.Unmarshal([]byte(body), &b); code != http.StatusCreated || err != nil {
		t.Fatalf("sparse snapshot: %d %s", code, body)
	}
	if code, body := s.control(t, http.MethodPost, "workspaces/default/home/snapshots/"+b.ID+"/restore", testControlKey, "alice", ""); code != http.StatusOK {
		t.Fatalf("sparse restore: %d %s", code, body)
	}
	if got := s.docker.files[s.vol]["small"]; got != "x"+strings.Repeat("\x00", 4095) {
		t.Fatalf("sparse file: %d bytes", len(got))
	}
}

func gz(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// store puts data into the backup store as it is, like a file that was damaged
// on disk or written by an older version.
func (s *safetyHome) store(t *testing.T, kind, home, id string, data []byte) {
	t.Helper()
	dir := filepath.Join(s.g.cfg.BackupDir, kind, naming.Volume("alice", home))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".tar.gz"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

const testBackupID = "20260101T000000Z"

// A stored backup with a fault anywhere, also at its very end, is refused
// before a workspace stops or a file changes.
func TestRestoreChecksTheWholeBackupFirst(t *testing.T) {
	good := []tarEntry{file("user/notes.txt", "old"), file("user/b", strings.Repeat("b", 2000))}
	full := rawTar(t, good...)
	badSum := gz(t, full)
	badSum[len(badSum)-8] ^= 0xff
	badMember := bytes.Clone(full)
	badMember[512+1024+10] ^= 0xff // the header of the second file
	for name, c := range map[string]struct {
		data []byte
		max  int64
		want int
	}{
		"checksum":          {badSum, 0, http.StatusBadGateway},
		"late member":       {gz(t, badMember), 0, http.StatusBadGateway},
		"no end marker":     {gz(t, full[:512+1024]), 0, http.StatusBadGateway},
		"cut gzip":          {gz(t, full)[:60], 0, http.StatusBadGateway},
		"late fifo":         {gz(t, rawTar(t, append(good, tarEntry{h: tar.Header{Name: "user/p", Typeflag: tar.TypeFifo}})...)), 0, http.StatusBadGateway},
		"larger than limit": {gz(t, full), int64(len(full)) - 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s := safetyHarness(t, c.max)
			s.store(t, kindSnapshot, "default", testBackupID, c.data)
			stops := s.docker.stops
			code, body := s.control(t, http.MethodPost, "workspaces/default/home/snapshots/"+testBackupID+"/restore", testControlKey, "alice", "")
			if code != c.want {
				t.Errorf("restore: %d %s, want %d", code, body, c.want)
			}
			s.homeKept(t, "restore")
			s.docker.mu.Lock()
			defer s.docker.mu.Unlock()
			if len(s.docker.tarPuts) != 0 || s.docker.stops != stops || !s.docker.ctrs[s.ctr].running {
				t.Errorf("the refused restore touched the workspace: puts %v, stops %d", s.docker.tarPuts, s.docker.stops-stops)
			}
		})
	}
}

// Docker fails while it extracts: the answer says that the home may be mixed
// and names the snapshot, which stays.
func TestPartialRestoreIsReported(t *testing.T) {
	s := safetyHarness(t, 0)
	s.store(t, kindSnapshot, "default", testBackupID, gz(t, rawTar(t, file("user/a", "1"), file("user/b", "2"))))
	s.docker.failPut = true
	code, body := s.control(t, http.MethodPost, "workspaces/default/home/snapshots/"+testBackupID+"/restore", testControlKey, "alice", "")
	if code != http.StatusBadGateway || !strings.Contains(body, testBackupID) || !strings.Contains(body, "mix of old and restored files") {
		t.Fatalf("partial restore: %d %s", code, body)
	}
	if strings.Contains(body, "no space left") {
		t.Fatalf("the daemon's message leaked: %s", body)
	}
	if len(s.stored(t)) != 1 {
		t.Fatal("the snapshot is gone")
	}
}

// From the moment the archive is read until the home is gone, no workspace of
// the home runs or starts: neither one that ran before nor a queued request.
func TestHomeIsLockedFromBackupToRemoval(t *testing.T) {
	for name, path := range map[string]string{"archive": "user/archive", "wipe": "sessions/%s/wipe-home"} {
		t.Run(name, func(t *testing.T) {
			s := safetyHarness(t, 0)
			if strings.Contains(path, "%s") {
				path = fmt.Sprintf(path, s.ctr)
			}
			queued := make(chan int, 1)
			mark := 0
			s.docker.mu.Lock()
			s.docker.onArchive = func(method, _ string) {
				if method != http.MethodGet || mark > 0 {
					return
				}
				mark = len(s.docker.reqLog)
				if s.docker.ctrs[s.ctr].running {
					t.Error("the workspace still runs while its home is archived")
				}
				go func() {
					code, _ := s.get(t, "/files/cwd", "alice", testAPIKey)
					queued <- code
				}()
				time.Sleep(100 * time.Millisecond) // the request waits for the lock now
			}
			s.docker.mu.Unlock()
			if code, body := s.control(t, http.MethodPost, path, testControlKey, "alice", ""); code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, code, body)
			}
			if code := <-queued; code != http.StatusOK {
				t.Errorf("queued request: %d", code)
			}
			s.docker.mu.Lock()
			defer s.docker.mu.Unlock()
			for _, r := range s.docker.reqLog[mark:] {
				if r == "DELETE /volumes/"+s.vol {
					return
				}
				if strings.HasPrefix(r, "POST /containers/") {
					t.Fatalf("%q before the home was removed: %v", r, s.docker.reqLog[mark:])
				}
			}
			t.Fatal("the home was not removed")
		})
	}
}

func TestFailedArchiveKeepsTheHome(t *testing.T) {
	s := safetyHarness(t, 0)
	s.failNext("GET /containers/"+naming.Archive("alice", "default")+"/archive", 1)
	code, body := s.control(t, http.MethodPost, "user/archive", testControlKey, "alice", "")
	if code != http.StatusBadGateway || !strings.Contains(body, `"homes":[]`) {
		t.Fatalf("failed archive: %d %s", code, body)
	}
	s.homeKept(t, "failed archive")
	if code, _ := s.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
		t.Fatalf("the workspace must start again on use: %d", code)
	}
}

// Docker removes the volume but the answer is an error: the home is reported
// as removed, or nobody would restore it.
func TestArchiveReportsAHomeThatIsGone(t *testing.T) {
	s := safetyHarness(t, 0)
	s.failNext("DELETE /volumes/"+s.vol, 1)
	s.docker.mu.Lock()
	s.docker.onArchive = func(string, string) { delete(s.docker.volumes, s.vol) }
	s.docker.mu.Unlock()
	code, body := s.control(t, http.MethodPost, "user/archive", testControlKey, "alice", "")
	if code != http.StatusOK || !strings.Contains(body, `"removed":true`) {
		t.Fatalf("%d %s", code, body)
	}
}
