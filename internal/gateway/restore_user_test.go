package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// user/restore writes only the named archives, and only homes that are absent.
func TestRestoreUserWritesOnlyAbsentHomes(t *testing.T) {
	s := safetyHarness(t, 0)
	const newer = "20260202T000000Z"
	old := gz(t, rawTar(t, file("user/notes.txt", "recorded")))
	s.store(t, kindArchived, "default", testBackupID, old)
	s.store(t, kindArchived, "default", newer, gz(t, rawTar(t, file("user/notes.txt", "another departure"))))
	restore := func(id string) (int, []RestoredHome) {
		t.Helper()
		code, body := s.control(t, http.MethodPost, "user/restore", testControlKey, "alice", `{"homes":[{"home":"default","backup":"`+id+`"}]}`)
		var out struct{ Homes []RestoredHome }
		if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Homes) != 1 {
			t.Fatalf("restore: %d %s", code, body)
		}
		return code, out.Homes
	}

	// The home exists (kept, or created again): untouched, nothing stops.
	stops := s.docker.stops
	if code, homes := restore(testBackupID); code != http.StatusOK || homes[0].Status != homeKept {
		t.Fatalf("existing home: %d %+v", code, homes)
	}
	s.homeKept(t, "existing home")
	if s.docker.stops != stops || !s.harness.ctr(s.ctr).running {
		t.Fatal("the workspace of an existing home was stopped")
	}

	if code, body := s.homes(t, http.MethodDelete, "default", "alice", nil); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, body)
	}
	if code, homes := restore("20250101T000000Z"); code != http.StatusBadGateway || homes[0].Status != homeFailed {
		t.Fatalf("missing archive: %d %+v", code, homes)
	}
	if s.docker.volumes[s.vol] != nil {
		t.Fatal("a missing archive created a home")
	}
	// Without a list nothing is guessed from old archives.
	for _, body := range []string{"", "{}", `{"homes":null}`} {
		if code, _ := s.control(t, http.MethodPost, "user/restore", testControlKey, "alice", body); code != http.StatusBadRequest {
			t.Fatalf("body %q: %d", body, code)
		}
	}
	// The named archive is used, not the newest.
	if code, homes := restore(testBackupID); code != http.StatusOK || homes[0].Status != homeRestored {
		t.Fatalf("absent home: %d %+v", code, homes)
	}
	if got := s.docker.files[s.vol]["notes.txt"]; got != "recorded" {
		t.Fatalf("restored %q", got)
	}
	// A failed extraction removes the home that it created, so the next try
	// restores all of it.
	_, _ = s.homes(t, http.MethodDelete, "default", "alice", nil)
	s.docker.failPut = true
	if code, homes := restore(testBackupID); code != http.StatusBadGateway || homes[0].Status != homeFailed || !strings.Contains(homes[0].Note, "partway") || !strings.Contains(homes[0].Note, "removed again") {
		t.Fatalf("failed extraction: %d %+v", code, homes)
	}
	if s.docker.volumes[s.vol] != nil {
		t.Fatal("the half-restored home is still there")
	}
	s.docker.failPut = false
	if _, homes := restore(testBackupID); homes[0].Status != homeRestored || s.docker.files[s.vol]["notes.txt"] != "recorded" {
		t.Fatalf("after a failed extraction: %+v", homes)
	}
}

// A workspace that creates the home while the archive is still being checked
// wins: the check under the locks decides, not the early one.
func TestRestoreUserChecksAbsenceUnderTheLock(t *testing.T) {
	s := safetyHarness(t, 0)
	s.store(t, kindArchived, "default", testBackupID, gz(t, rawTar(t, file("user/notes.txt", "old"))))
	unlock := s.g.mgr.holdHome("alice", "default")
	s.docker.mu.Lock()
	labels := s.docker.volumes[s.vol]
	delete(s.docker.volumes, s.vol)
	n := len(s.docker.reqLog)
	s.docker.mu.Unlock()
	done := make(chan string, 1)
	go func() {
		_, body := s.control(t, http.MethodPost, "user/restore", testControlKey, "alice", `{"homes":[{"home":"default","backup":"`+testBackupID+`"}]}`)
		done <- body
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.docker.mu.Lock()
		checked := slices.Contains(s.docker.reqLog[n:], "GET /volumes/"+s.vol)
		s.docker.mu.Unlock()
		if checked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no early check")
		}
		time.Sleep(time.Millisecond)
	}
	s.docker.mu.Lock()
	s.docker.volumes[s.vol] = labels
	s.docker.mu.Unlock()
	unlock()
	if body := <-done; !strings.Contains(body, `"status":"kept"`) {
		t.Fatalf("restore: %s", body)
	}
	s.homeKept(t, "home created meanwhile")
}
