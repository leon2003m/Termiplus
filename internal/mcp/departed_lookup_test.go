package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func (f *departedFixture) known(t *testing.T, subjects ...string) {
	t.Helper()
	for _, sub := range subjects {
		if err := f.ids.Record(sub, "owui-"+sub); err != nil {
			t.Fatal(err)
		}
	}
}

// A user who is missing in the listing is deleted only if the directory says
// so when it is asked directly.
func TestMissingUserIsLookedUp(t *testing.T) {
	f := newDepartedFixture(t)
	f.known(t, "u-dave", "u-gone", "u-hidden", "u-off", "u-unclear", "u-dave2")
	f.dir.unlisted = []DirUser{{ID: "u-hidden", Enabled: true}, {ID: "u-off", Username: "off"}, {ID: "u-dave2", Enabled: true}}
	f.dir.userErr = map[string]error{"u-unclear": errors.New("status 503")}
	f.check(t)
	got := map[string]string{}
	for _, e := range f.store.list() {
		got[e.Subject] = e.Reason
	}
	if len(got) != 3 || got["u-gone"] != "deleted" || got["u-off"] != "disabled" || got["u-erin"] != "disabled" {
		t.Fatalf("records: %v", got)
	}

	// The listing loses erin, who is enabled again and must not be archived. The
	// same goes for anyone who cannot be looked up.
	f.dir.users = f.dir.users[:1]
	f.dir.unlisted = append(f.dir.unlisted, DirUser{ID: "u-erin", Username: "erin", Enabled: true})
	f.dir.userErr["u-gone"] = errors.New("status 503")
	f.advance(departedAfter)
	f.check(t)
	if calls := strings.Join(f.hb.called(), ","); strings.Contains(calls, "erin") || strings.Contains(calls, "gone") {
		t.Fatalf("calls: %s", calls)
	}
	if f.entry("u-erin") != nil || f.entry("u-gone") == nil {
		t.Fatalf("records: %+v", f.store.list())
	}
}

// A returning user whose record is still open is not taken for deleted either.
func TestMissingReturnedUserIsLookedUp(t *testing.T) {
	f := newDepartedFixture(t)
	f.archive(t)
	f.dir.users[1].Enabled = true
	f.hb.fail["u-erin"] = true
	f.check(t)
	f.dir.users = f.dir.users[:1]
	f.dir.userErr = map[string]error{"u-erin": errors.New("status 503")}
	f.check(t)
	if e := f.entry("u-erin"); e == nil || e.ReturnedAt == nil || e.Reason != "disabled" {
		t.Fatalf("entry: %+v", e)
	}
}

// A wrong realm answers, but knows (almost) nobody.
func TestManyMissingUsersStopTheRound(t *testing.T) {
	for name, known := range map[string][]string{
		"one of one":   {"u-1"},
		"two of three": {"u-1", "u-2", "u-dave"},
	} {
		f := newDepartedFixture(t)
		f.known(t, known...)
		err := f.s.CheckDeparted(context.Background())
		if err == nil || !strings.Contains(err.Error(), "more than half") {
			t.Errorf("%s: %v", name, err)
		}
		if got := f.store.list(); len(got) != 0 { // not even erin, who is disabled
			t.Errorf("%s: %+v", name, got)
		}
	}
	f := newDepartedFixture(t)
	f.known(t, "u-1", "u-dave") // exactly half
	f.check(t)
	if e := f.entry("u-1"); e == nil || e.Reason != "deleted" {
		t.Errorf("one of two: %+v", e)
	}
}

// An admin's archive waits for a running round. The user may be enabled again
// by then.
func TestManageDepartedLooksUpAfterTheLock(t *testing.T) {
	f := newDepartedFixture(t)
	f.s.departed.run.Lock()
	done := make(chan string, 1)
	go func() {
		text, _ := toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "archive", "username": "erin", "_confirmed": true}))
		done <- text
	}()
	time.Sleep(100 * time.Millisecond) // the call waits for the lock now
	f.dir.users = []DirUser{f.dir.users[0], {ID: "u-erin", Username: "erin", Enabled: true}}
	f.s.departed.run.Unlock()
	if text := <-done; !strings.Contains(text, "still enabled") || len(f.hb.called()) != 0 {
		t.Fatalf("%s, calls %v", text, f.hb.called())
	}
}

// An incomplete home is named in every round, also after a restart, until it
// is restored.
func TestIncompleteRestoreStaysVisible(t *testing.T) {
	incomplete := func([]ArchiveRef) (json.RawMessage, error) {
		return badGateway(`[{"home":"default","backup":"20261101T120000Z","status":"incomplete","note":"x"}]`)
	}
	lost := func([]ArchiveRef) (json.RawMessage, error) { return nil, errors.New("connection reset") }
	for name, first := range map[string]func([]ArchiveRef) (json.RawMessage, error){"incomplete": incomplete, "no answer": lost} {
		t.Run(name, func(t *testing.T) {
			f := newDepartedFixture(t)
			f.archive(t)
			f.dir.users[1].Enabled = true
			f.hb.answer = func(_, _ string, refs []ArchiveRef) (json.RawMessage, error) {
				if data, _ := os.ReadFile(f.path); !strings.Contains(string(data), `"incomplete": true`) {
					t.Errorf("a crash now would hide the attempt: %s", data)
				}
				return first(refs)
			}
			f.check(t)
			f.hb.answer = func(_, _ string, refs []ArchiveRef) (json.RawMessage, error) {
				return restoreAnswer("kept", refs...), nil
			}
			for range 2 {
				f.reopen(t)
				f.check(t)
				if e := f.entry("u-erin"); e == nil || !strings.Contains(e.Error, incompleteNote) || !strings.Contains(e.Error, "20261101T120000Z") {
					t.Fatalf("the incomplete home was hidden: %+v", e)
				}
			}
			f.hb.answer = nil // an admin deleted the home
			f.check(t)
			if e := f.entry("u-erin"); e != nil {
				t.Fatalf("restored, but open: %+v", e)
			}
		})
	}
}

// A refused call and an ordinary existing home are not "incomplete".
func TestKeptHomeIsNotIncomplete(t *testing.T) {
	f := newDepartedFixture(t)
	f.archive(t)
	f.dir.users[1].Enabled = true
	f.hb.answer = func(string, string, []ArchiveRef) (json.RawMessage, error) {
		return nil, &gatewayError{method: "POST", status: http.StatusUnauthorized, detail: "unauthorized"}
	}
	f.check(t)
	f.hb.answer = func(_, _ string, refs []ArchiveRef) (json.RawMessage, error) {
		return restoreAnswer("kept", refs...), nil
	}
	f.check(t)
	if e := f.entry("u-erin"); e == nil || strings.Contains(e.Error, incompleteNote) || strings.Contains(string(e.Result), "incomplete") {
		t.Fatalf("entry: %+v %s", e, e.Result)
	}
}

// A new archive replaces the receipt of the same volume, and only that.
func TestReceiptOfAHomeThatWasNotRemoved(t *testing.T) {
	old := departedHome{Home: "a", Backup: "20261101T120000Z", Removed: true}
	for created, want := range map[string]int{
		"2026-11-01T12:30:00+01:00": 1, // older than the archive: the same volume
		"2026-11-01T14:00:00+01:00": 2, // a new home: the old one was removed
		"":                          2, // unknown: keep both
	} {
		h := departedHomes{Homes: []departedHome{old}}
		h.addArchived([]departedHome{{Home: "a", Backup: "20261102T120000Z", Removed: true, Created: created}})
		if len(h.Homes) != want {
			t.Errorf("created %q: %+v", created, h.Homes)
		}
	}
}
