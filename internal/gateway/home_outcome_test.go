package gateway

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termiplus/internal/hometar"
	"termiplus/internal/mcp"
	"termiplus/internal/naming"
)

// Tests that the gateway reports what it does not know: a removal without a
// clear outcome, a home that it could not fill, an archive that was cut.

func (s *safetyHome) archiveUser(t *testing.T) (int, []ArchivedHome, string) {
	t.Helper()
	code, body := s.control(t, http.MethodPost, "user/archive", testControlKey, "alice", "")
	var out struct{ Homes []ArchivedHome }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%d %s", code, body)
	}
	return code, out.Homes, body
}

// Only a definite refusal, with the volume still there, counts as kept.
func TestArchiveReportsAnUnknownRemovalAsRemoved(t *testing.T) {
	inspectFails := func(s *safetyHome) {
		s.docker.mu.Lock()
		defer s.docker.mu.Unlock()
		s.docker.onArchive = func(string, string) { s.docker.fail = map[string]int{"GET /volumes/" + s.vol: 99} }
	}
	for name, c := range map[string]struct {
		prepare func(s *safetyHome)
		code    int
		removed bool
	}{
		"no clear answer": {func(s *safetyHome) { s.failNext("DELETE /volumes/"+s.vol, 1) }, http.StatusBadGateway, true},
		"inspect fails":   {inspectFails, http.StatusBadGateway, true},
		"refused": {func(s *safetyHome) {
			s.docker.failCode = http.StatusConflict
			s.failNext("DELETE /volumes/"+s.vol, 1)
		}, http.StatusOK, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := safetyHarness(t, 0)
			c.prepare(s)
			code, homes, body := s.archiveUser(t)
			if code != c.code || len(homes) != 1 || homes[0].Removed != c.removed || homes[0].Backup == "" || homes[0].Note == "" {
				t.Fatalf("%d %s", code, body)
			}
			if c.removed && !strings.Contains(body, errRemovalUnknown.Error()) {
				t.Errorf("the reason is missing: %s", body)
			}
			s.homeKept(t, name)
		})
	}
}

// One home that cannot be archived stops neither the others nor the removal of
// the sandboxes, and stays as it is with its workspace.
func TestArchiveContinuesAfterAFailedHome(t *testing.T) {
	backups := withBackups(t, 5, true)
	h := newHarness(t, func(o *harnessOpts) {
		backups(o)
		inner := o.gateway
		o.gateway = func(c *Config) {
			inner(c)
			c.Policies["zeta"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256}
		}
	})
	s := &safetyHome{h, naming.Volume("alice", "default"), naming.Container("alice", "default")}
	for _, p := range []string{"/files/cwd", "/p/zeta/files/cwd"} {
		if code, b := s.get(t, p, "alice", testAPIKey); code != http.StatusOK {
			t.Fatalf("start %s: %d %s", p, code, b)
		}
	}
	if code, b := s.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"scratch"}`); code >= 300 {
		t.Fatalf("sandbox: %d %s", code, b)
	}
	s.docker.mu.Lock()
	s.docker.files[s.vol] = map[string]string{"notes.txt": "new"}
	s.docker.rawTar = map[string][]byte{s.vol: rawTar(t, tarEntry{h: tar.Header{Name: "user/pipe", Typeflag: tar.TypeFifo}})}
	s.docker.mu.Unlock()

	code, homes, body := s.archiveUser(t)
	if code != http.StatusBadGateway || len(homes) != 1 || homes[0].Home != "zeta" || !homes[0].Removed || !strings.Contains(body, "user/pipe") {
		t.Fatalf("%d %s", code, body)
	}
	s.homeKept(t, "failed backup")
	s.docker.mu.Lock()
	defer s.docker.mu.Unlock()
	if len(s.docker.ctrs) != 1 || s.docker.ctrs[s.ctr] == nil || s.docker.ctrs[s.ctr].running {
		t.Errorf("want only the stopped workspace of the failed home: %v", s.docker.ctrs)
	}
}

// Without ALLOW_HOME_REMOVE the half-restored home stays, and says so.
func TestFailedRestoreThatCannotBeUndoneIsIncomplete(t *testing.T) {
	adminOpt, _ := withAdmin(t)
	backups := withBackups(t, 5, false)
	h := newHarness(t, func(o *harnessOpts) {
		adminOpt(o)
		admin := o.gateway
		backups(o)
		inner := o.gateway
		o.gateway = func(c *Config) { admin(c); inner(c) }
	})
	s := &safetyHome{h, naming.Volume("alice", "default"), naming.Container("alice", "default")}
	s.store(t, kindArchived, "default", testBackupID, gz(t, rawTar(t, file("user/notes.txt", "1"), file("user/z.txt", "2"))))
	s.docker.failPut = true
	code, body := s.control(t, http.MethodPost, "user/restore", testControlKey, "alice", `{"homes":[{"home":"default","backup":"`+testBackupID+`"}]}`)
	if code != http.StatusBadGateway || !strings.Contains(body, `"status":"incomplete"`) || !strings.Contains(body, errHomeIncomplete.Error()) {
		t.Fatalf("%d %s", code, body)
	}
	if s.docker.volumes[s.vol] == nil {
		t.Fatal("the proxy let the home be removed")
	}
	h.noHelpersLeft(t)
	// The admin import says the same.
	if code, b := h.homes(t, http.MethodPut, "default/archive", "carol", homeTar(t, map[string]string{"user/a": "1"})); code != http.StatusBadGateway || !strings.Contains(string(b), errHomeIncomplete.Error()) {
		t.Fatalf("admin import: %d %s", code, b)
	}
}

// The cleanup works after the request is gone, and never touches a home that
// was there before.
func TestFailedImportRemovesOnlyItsOwnHome(t *testing.T) {
	s := safetyHarness(t, 0)
	broken := func(cancel func()) io.Reader {
		raw := rawTar(t, file("user/a", "1"), file("user/b", "2"))
		return io.MultiReader(bytes.NewReader(raw[:1536]), readerFunc(func([]byte) (int, error) {
			cancel()
			return 0, errors.New("the upload broke off")
		}))
	}
	for _, user := range []string{"alice", "carol"} {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := s.g.mgr.importHome(ctx, user, "default", broken(cancel))
		cancel()
		if !errors.Is(err, errPartialRestore) {
			t.Fatalf("%s: %v", user, err)
		}
		if user == "carol" && !errors.Is(err, errNewHomeRemoved) {
			t.Fatalf("%s: %v", user, err)
		}
	}
	s.homeKept(t, "failed import into an existing home")
	s.docker.mu.Lock()
	defer s.docker.mu.Unlock()
	if s.docker.volumes[naming.Volume("carol", "default")] != nil {
		t.Fatal("the new, incomplete home was left behind")
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// An upload that was cut between two entries is an error, not a short home.
func TestImportNeedsTheEndMarker(t *testing.T) {
	s := safetyHarness(t, 0)
	raw := rawTar(t, file("user/a", "1"), file("user/b", "2"))
	for name, cut := range map[string][]byte{
		"between entries": raw[:512+1024], "after the last entry": raw[:len(raw)-1024], "half a marker": raw[:len(raw)-512], "empty": {},
	} {
		if err := rerootHomeTar(bytes.NewReader(cut), io.Discard); !errors.Is(err, hometar.ErrTruncated) {
			t.Errorf("%s: %v", name, err)
		}
		code, body := s.homes(t, http.MethodPut, "default/archive", "alice", bytes.NewReader(cut))
		if code != http.StatusBadGateway || !strings.Contains(string(body), errPartialRestore.Error()) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if code, body := s.homes(t, http.MethodPut, "default/archive", "alice", bytes.NewReader(raw)); code != http.StatusNoContent {
		t.Errorf("complete archive: %d %s", code, body)
	}
}

// Archives of the usual tools pass.
func TestImportAcceptsArchivesOfTarTools(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "user", "a"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"tar", "bsdtar"} {
		for _, dest := range []string{"file", "pipe"} {
			t.Run(tool+" to a "+dest, func(t *testing.T) {
				if _, err := exec.LookPath(tool); err != nil {
					t.Skip(err)
				}
				out := filepath.Join(t.TempDir(), "home.tar")
				if dest == "pipe" {
					raw, err := exec.Command(tool, "-C", dir, "-cf", "-", "user").Output()
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(out, raw, 0o600); err != nil {
						t.Fatal(err)
					}
				} else if b, err := exec.Command(tool, "-C", dir, "-cf", out, "user").CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, b)
				}
				f, err := os.Open(out)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				var got bytes.Buffer
				if err := rerootHomeTar(f, &got); err != nil {
					t.Fatal(err)
				}
				if names := tarNames(t, got.Bytes()); len(names) != 1 || names["a"] != "1" {
					t.Fatalf("%v", names)
				}
			})
		}
	}
}

// Through the MCP server: after a removal without a clear answer the home
// comes back, whether Docker finished the removal later or not.
func TestDepartedUserWithAnUnknownRemoval(t *testing.T) {
	for _, late := range []bool{true, false} {
		c := newHomesChain(t, withBackups(t, 3, true))
		dir := &fakeDir{users: []mcp.DirUser{{ID: "alice", Username: "alice"}, {ID: "kc-root", Username: "root", Enabled: true}}}
		ids, _ := mcp.OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
		path := filepath.Join(t.TempDir(), "departed.json")
		store, err := mcp.OpenDepartedStore(path)
		if err != nil {
			t.Fatal(err)
		}
		audit, _ := mcp.OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"), 0)
		c.srv.WithDirectory(dir, "").WithIdentities(ids).WithDeparted(store, 0).WithAuditLog(audit)
		if code, b := c.h.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
			t.Fatalf("start: %d %s", code, b)
		}
		vol := naming.Volume("alice", "default")
		c.setFiles(vol, map[string]string{"thesis.tex": "chapter 1"})
		c.h.docker.mu.Lock()
		c.h.docker.volAge = time.Hour
		c.h.docker.mu.Unlock()
		record := func() mcp.DepartedEntry {
			t.Helper()
			var list []mcp.DepartedEntry
			raw, _ := os.ReadFile(path)
			if err := json.Unmarshal(raw, &list); err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 {
				t.Fatalf("records: %s", raw)
			}
			return list[0]
		}
		round := func() {
			t.Helper()
			if err := c.srv.CheckDeparted(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		c.h.failNext("DELETE /volumes/"+vol, 1)
		round()
		if e := record(); e.ArchivedAt != nil || e.Error == "" || !strings.Contains(string(e.Result), `"removed": true`) {
			t.Fatalf("late=%v: an unknown removal must stay open with a receipt: %+v %s", late, e, e.Result)
		}
		if late {
			c.h.docker.mu.Lock()
			delete(c.h.docker.volumes, vol)
			delete(c.h.docker.files, vol)
			c.h.docker.mu.Unlock()
		}
		round()
		if e := record(); e.ArchivedAt == nil || strings.Count(string(e.Result), `"backup"`) != 1 {
			t.Fatalf("late=%v: want one receipt: %+v %s", late, e, e.Result)
		}
		dir.set("alice", true)
		round()
		if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "alice") {
			t.Errorf("late=%v: the record is still open: %s", late, raw)
		}
		if c.files(vol)["thesis.tex"] != "chapter 1" {
			t.Errorf("late=%v: the home is not back: %v", late, c.files(vol))
		}
	}
}
