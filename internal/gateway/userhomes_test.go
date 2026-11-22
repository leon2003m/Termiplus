package gateway

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"termiplus/internal/naming"
)

// Stored snapshots are filed under the home volume name, a hash of the user
// id. While that volume carries another owner's label (a hash collision),
// none of its snapshots may be listed, downloaded, deleted or restored
// (test-plan GW-02).
func TestSnapshotsRefusedForForeignHome(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, false))
	vol := naming.Volume("alice", "default")
	b, err := h.g.backups.create(kindSnapshot, vol, false, func(w io.Writer) error {
		_, err := io.WriteString(w, "not really a tar")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	snapFile := ""
	_ = filepath.Walk(h.g.cfg.BackupDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.Contains(p, b.ID) {
			snapFile = p
		}
		return nil
	})
	if snapFile == "" {
		t.Fatal("snapshot file not found on disk")
	}

	// Absent home: the user's own snapshots stay reachable.
	if code, body := h.control(t, http.MethodGet, "workspaces/default/home/snapshots", testControlKey, "alice", ""); code != 200 || !strings.Contains(body, b.ID) {
		t.Fatalf("list with no home volume: %d %s", code, body)
	}

	h.docker.mu.Lock()
	h.docker.volumes[vol] = map[string]string{naming.LabelUser: "mallory"}
	h.docker.mu.Unlock()

	base := "workspaces/default/home/snapshots"
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, base},
		{http.MethodGet, base + "/" + b.ID},
		{http.MethodDelete, base + "/" + b.ID},
		{http.MethodPost, base + "/" + b.ID + "/restore"},
	} {
		code, body := h.control(t, req.method, req.path, testControlKey, "alice", "")
		if code != http.StatusNotFound && code != http.StatusForbidden {
			t.Errorf("%s %s on a foreign home: %d %s", req.method, req.path, code, body)
		}
		if strings.Contains(body, b.ID) || strings.Contains(body, "not really a tar") {
			t.Errorf("%s %s leaked the snapshot: %s", req.method, req.path, body)
		}
	}
	if _, err := os.Stat(snapFile); err != nil {
		t.Fatalf("snapshot file was touched: %v", err)
	}
	h.docker.mu.Lock()
	puts := len(h.docker.tarPuts)
	h.docker.mu.Unlock()
	if puts != 0 {
		t.Fatalf("restore reached the home volume: %d entries", puts)
	}

	// Own home again: everything works.
	h.docker.mu.Lock()
	h.docker.volumes[vol] = map[string]string{naming.LabelUser: "alice", naming.ManagedLabel: naming.ManagedValue}
	h.docker.mu.Unlock()
	if code, body := h.control(t, http.MethodGet, base+"/"+b.ID, testControlKey, "alice", ""); code != 200 || !strings.Contains(body, "not really a tar") {
		t.Fatalf("download from own home: %d %q", code, body)
	}
	if code, body := h.control(t, http.MethodDelete, base+"/"+b.ID, testControlKey, "alice", ""); code != http.StatusNoContent {
		t.Fatalf("delete from own home: %d %s", code, body)
	}
}
