package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests that a departure record keeps what is needed to bring a user's homes
// back until they are back.

// reopen is an MCP restart: the state comes from the file.
func (f *departedFixture) reopen(t *testing.T) {
	t.Helper()
	store, err := OpenDepartedStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.store, f.s.departed.store = store, store
}

// archive makes erin depart and be archived.
func (f *departedFixture) archive(t *testing.T) {
	t.Helper()
	f.check(t)
	f.advance(departedAfter)
	f.check(t)
}

func (f *departedFixture) admin(t *testing.T, action string) (string, bool) {
	t.Helper()
	return toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": action, "username": "erin", "_confirmed": true}))
}

func badGateway(homes string) (json.RawMessage, error) {
	return json.RawMessage(`{"detail":"could not","homes":` + homes + `}`), &gatewayError{method: "POST", status: http.StatusBadGateway, detail: "could not"}
}

func TestCheckDepartedEmptyListingKeepsOverdueRecords(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	f.advance(2 * departedAfter)
	before := f.store.list()
	users := f.dir.users
	f.dir.users = nil
	if err := f.s.CheckDeparted(context.Background()); err == nil {
		t.Error("an empty listing must be an error")
	}
	if after := f.store.list(); !reflect.DeepEqual(before, after) {
		t.Errorf("changed: %+v", after)
	}
	if calls := f.hb.called(); len(calls) != 0 {
		t.Errorf("destructive calls: %v", calls)
	}
	f.dir.users = users
	f.check(t)
	if len(f.hb.called()) != 1 {
		t.Errorf("a good listing must archive: %v", f.hb.called())
	}
}

func TestReturnIsRetriedUntilRestored(t *testing.T) {
	f := newDepartedFixture(t)
	f.archive(t)
	f.dir.users[1].Enabled = true
	f.hb.fail["u-erin"] = true
	f.hb.reset()
	f.check(t)
	e := f.entry("u-erin")
	if e == nil || e.ReturnedAt == nil || !strings.Contains(e.Error, "gateway refused") {
		t.Fatalf("a failed restore must keep the record with the error: %+v", e)
	}
	f.reopen(t)
	// However long it takes, a user who is back is never archived.
	f.advance(10 * departedAfter)
	f.check(t)
	f.hb.fail["u-erin"] = false
	f.check(t)
	if got := strings.Join(f.hb.called(), ","); got != "u-erin:restore,u-erin:restore,u-erin:restore" {
		t.Fatalf("calls: %s", got)
	}
	if e := f.entry("u-erin"); e != nil {
		t.Fatalf("restored, but the record is still open: %+v", e)
	}
	f.reopen(t)
	if len(f.store.list()) != 0 {
		t.Fatal("the closed record is still in the file")
	}
}

// An archive attempt that failed after it removed a home also needs a restore,
// although the user was never "archived"; and a returning user with an old
// start time is not archived again.
func TestReturnAfterPartialArchive(t *testing.T) {
	f := newDepartedFixture(t)
	f.hb.answer = func(_, action string, refs []ArchiveRef) (json.RawMessage, error) {
		if action == "restore" {
			return restoreAnswer("restored", refs...), nil
		}
		return badGateway(`[{"home":"a","backup":"20261101T120000Z","removed":true}]`)
	}
	f.archive(t)
	if e := f.entry("u-erin"); e.ArchivedAt != nil || e.Error == "" {
		t.Fatalf("setup: %+v", e)
	}
	f.dir.users[1].Enabled = true
	f.hb.reset()
	f.check(t)
	if got := strings.Join(f.hb.called(), ","); got != "u-erin:restore" {
		t.Fatalf("calls: %s", got)
	}
	if want := [][]ArchiveRef{{{"a", "20261101T120000Z"}}}; !reflect.DeepEqual(f.hb.refs, want) {
		t.Fatalf("restored %v, want %v", f.hb.refs, want)
	}
	if f.entry("u-erin") != nil {
		t.Fatal("record still open")
	}
}

// Receipts survive further attempts and restarts, per user id and home. Homes
// that were kept are not restored.
func TestReceiptsAreMergedAcrossAttempts(t *testing.T) {
	f := newDepartedFixture(t)
	if err := f.ids.Record("u-erin", "owui-erin"); err != nil {
		t.Fatal(err)
	}
	round := 0
	f.hb.answer = func(id, action string, refs []ArchiveRef) (json.RawMessage, error) {
		switch {
		case action == "restore":
			return restoreAnswer("restored", refs...), nil
		case id == "u-erin":
			return json.RawMessage(`{"homes":[]}`), nil
		case round == 1:
			return badGateway(`[{"home":"a","backup":"20261101T000001Z","removed":true},{"home":"k","backup":"20261101T000002Z","removed":false}]`)
		}
		// "a" was used again in between, so it is archived a second time.
		return json.RawMessage(`{"homes":[{"home":"a","backup":"20261102T000001Z","removed":true},{"home":"b","backup":"20261102T000002Z","removed":true},{"home":"k","backup":"20261102T000003Z","removed":false}]}`), nil
	}
	f.check(t)
	f.advance(departedAfter)
	round = 1
	f.check(t)
	f.reopen(t)
	round = 2
	f.check(t)
	f.reopen(t)
	if e := f.entry("u-erin"); e.ArchivedAt == nil || e.Error != "" {
		t.Fatalf("archived: %+v", e)
	}
	f.dir.users[1].Enabled = true
	f.check(t)
	// The newest state of "a" first.
	want := [][]ArchiveRef{{{"b", "20261102T000002Z"}, {"a", "20261102T000001Z"}, {"a", "20261101T000001Z"}}}
	if !reflect.DeepEqual(f.hb.refs, want) {
		t.Fatalf("restored %v, want %v", f.hb.refs, want)
	}
	if f.entry("u-erin") != nil {
		t.Fatal("record still open")
	}
}

// With every home kept there is nothing to restore: the record just closes.
func TestReturnWithKeptHomes(t *testing.T) {
	f := newDepartedFixture(t)
	f.hb.answer = func(string, string, []ArchiveRef) (json.RawMessage, error) {
		return json.RawMessage(`{"homes":[{"home":"default","backup":"20261101T120000Z","removed":false}]}`), nil
	}
	f.archive(t)
	f.hb.reset()
	f.dir.users[1].Enabled = true
	f.check(t)
	if f.entry("u-erin") != nil || len(f.hb.called()) != 0 {
		t.Fatalf("entry %+v, calls %v", f.entry("u-erin"), f.hb.called())
	}
}

// Homes that exist again, or a restore that failed partway, leave the record
// open until an admin resolves it.
func TestUnresolvedReturnAndResolve(t *testing.T) {
	f := newDepartedFixture(t)
	if text, isErr := f.admin(t, "resolve"); !isErr {
		t.Fatalf("resolve without a record: %s", text)
	}
	f.archive(t)
	if text, isErr := f.admin(t, "resolve"); !isErr || !strings.Contains(text, "not enabled") {
		t.Fatalf("resolve of a user who is still away: %s", text)
	}
	f.dir.users[1].Enabled = true
	if text, isErr := f.admin(t, "resolve"); !isErr || !strings.Contains(text, "run the restore first") {
		t.Fatalf("resolve before a restore was tried: %s", text)
	}
	f.hb.answer = func(_, _ string, refs []ArchiveRef) (json.RawMessage, error) {
		return badGateway(`[{"home":"default","backup":"20261101T120000Z","status":"failed","note":"stopped partway"}]`)
	}
	f.check(t)
	if e := f.entry("u-erin"); e == nil || !strings.Contains(e.Error, "stopped partway") {
		t.Fatalf("failed extraction: %+v", e)
	}
	// The half-written home exists now. That does not count as restored.
	f.hb.answer = func(_, _ string, refs []ArchiveRef) (json.RawMessage, error) {
		return restoreAnswer("kept", refs...), nil
	}
	f.reopen(t)
	f.check(t)
	if text, isErr := f.admin(t, "restore"); !isErr {
		t.Fatalf("restore over an existing home: %s", text)
	}
	e := f.entry("u-erin")
	if e == nil || e.ReturnedAt == nil || !strings.Contains(e.Error, "20261101T120000Z") {
		t.Fatalf("kept home: %+v", e)
	}

	args := map[string]any{"action": "resolve", "username": "erin"}
	if resp := consoleToolCall(t, f.s, "admin-tok", "manage_departed", args); resp.Error == nil || resp.Error.Code != codeConfirmRequired {
		t.Fatalf("unconfirmed: %+v", resp.Error)
	}
	args["_confirmed"] = true
	if resp := consoleToolCall(t, f.s, "user-tok", "manage_departed", args); resp.Error == nil || resp.Error.Code != codeForbidden {
		t.Fatalf("ordinary user: %+v", resp.Error)
	}
	if f.entry("u-erin") == nil {
		t.Fatal("a refused resolve closed the record")
	}
	if text, isErr := f.admin(t, "resolve"); isErr {
		t.Fatalf("resolve: %s", text)
	}
	f.reopen(t)
	f.check(t)
	if e := f.entry("u-erin"); e != nil {
		t.Fatalf("resolved, but open again: %+v", e)
	}
	rows, _ := f.s.auditLog.Read(AuditFilter{Tool: "manage_departed", Actor: "carol"})
	if len(rows) == 0 || rows[0].Args["action"] != "resolve" || rows[0].Outcome != "ok" {
		t.Fatalf("audit: %+v", rows)
	}
}

// A resolve that cannot be stored is not reported as done.
func TestResolveNeedsTheStore(t *testing.T) {
	f := newDepartedFixture(t)
	f.archive(t)
	f.dir.users[1].Enabled = true
	f.hb.fail["u-erin"] = true
	f.check(t)
	f.store.path = f.path + "/nope/departed.json"
	if text, isErr := f.admin(t, "resolve"); !isErr || f.entry("u-erin") == nil {
		t.Fatalf("resolve without a store: %s", text)
	}
}

// The outcome of an archive call is unknown when no answer comes. The record
// says so on disk before the call, and later successes do not hide it.
func TestUnconfirmedArchiveStaysVisible(t *testing.T) {
	f := newDepartedFixture(t)
	f.hb.answer = func(string, string, []ArchiveRef) (json.RawMessage, error) {
		if data, _ := os.ReadFile(f.path); !strings.Contains(string(data), `"unconfirmed": true`) {
			t.Errorf("a crash now would hide the attempt: %s", data)
		}
		return nil, errors.New("connection reset")
	}
	f.archive(t)
	f.hb.answer = func(_, action string, _ []ArchiveRef) (json.RawMessage, error) {
		return json.RawMessage(`{"homes":[]}`), nil
	}
	f.reopen(t)
	f.check(t)
	if e := f.entry("u-erin"); e.ArchivedAt == nil {
		t.Fatalf("retry: %+v", e)
	}
	f.dir.users[1].Enabled = true
	f.check(t)
	if e := f.entry("u-erin"); e == nil || !strings.Contains(e.Error, "without an answer") {
		t.Fatalf("a possible loss was hidden: %+v", e)
	}
}

// Calls that never ran do not count as unknown.
func TestArchiveThatDidNotRunIsNotUnconfirmed(t *testing.T) {
	for name, err := range map[string]error{
		"gateway down": &url.Error{Op: "Post", URL: "http://gw", Err: &net.OpError{Op: "dial", Err: errors.New("refused")}},
		"refused":      &gatewayError{method: "POST", status: 401, detail: "unauthorized"},
	} {
		f := newDepartedFixture(t)
		f.hb.answer = func(string, string, []ArchiveRef) (json.RawMessage, error) { return nil, err }
		f.archive(t)
		f.dir.users[1].Enabled = true
		f.check(t)
		if e := f.entry("u-erin"); e != nil {
			t.Errorf("%s: %+v", name, e)
		}
	}
}

// Without a record on disk nothing is archived.
func TestArchiveNeedsTheStore(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	f.store.path = f.path + "/nope/departed.json"
	f.advance(departedAfter)
	f.check(t)
	if calls := f.hb.called(); len(calls) != 0 {
		t.Fatalf("calls: %v", calls)
	}
}

// Records of 1.3: a complete answer has receipts, an error has lost them.
func TestRecordsOfOlderVersions(t *testing.T) {
	f := newDepartedFixture(t)
	f.dir.users[1].Enabled = true
	f.dir.users[0].Enabled = true
	old := `[
	 {"subject":"u-dave","username":"dave","reason":"disabled","since":"2026-10-01T00:00:00Z","result":{"u-dave":{"error":"gateway POST: 502 could not archive all homes"}},"error":"gateway POST: 502"},
	 {"subject":"u-erin","username":"erin","reason":"disabled","since":"2026-10-01T00:00:00Z","archived_at":"2026-10-02T00:00:00Z","result":{"owui-erin":{"homes":[{"home":"default","backup":"20261002T000000Z","removed":true}]}}}]`
	if err := os.WriteFile(f.path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	f.check(t)
	// The user id comes from the record, not from today's identity store.
	if got := strings.Join(f.hb.called(), ","); got != "owui-erin:restore" {
		t.Fatalf("calls: %s", got)
	}
	if f.entry("u-erin") != nil {
		t.Error("erin is restored")
	}
	if e := f.entry("u-dave"); e == nil || e.ReturnedAt == nil {
		t.Errorf("dave's lost receipts must stay visible: %+v", e)
	}
}

// A user who leaves again before everything is restored starts a new grace
// period, and the open receipts stay.
func TestLeavingAgainKeepsReceipts(t *testing.T) {
	f := newDepartedFixture(t)
	f.archive(t)
	f.dir.users[1].Enabled = true
	f.hb.fail["u-erin"] = true
	f.check(t)
	f.dir.users[1].Enabled = false
	f.advance(time.Hour)
	f.hb.reset()
	f.check(t)
	e := f.entry("u-erin")
	if e == nil || e.ReturnedAt != nil || e.ArchivedAt != nil || !e.Since.Equal(*f.clock) || len(f.hb.called()) != 0 {
		t.Fatalf("new departure: %+v, calls %v", e, f.hb.called())
	}
	if !strings.Contains(string(e.Result), "20261101T120000Z") {
		t.Fatalf("receipt lost: %s", e.Result)
	}
}

// The gateway's partial result comes with a 502 and must reach the record.
func TestUserHomesKeepsPartialResults(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 1024)
		n, _ := r.Body.Read(b)
		body = string(b[:n])
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"detail":"could not","homes":[{"home":"a","backup":"x","removed":true}]}`))
	}))
	defer srv.Close()
	b := NewGatewayBackend(srv.URL, "", "ck", "")
	raw, err := b.UserHomes(context.Background(), "u", "archive")
	if homes, ok := parseHomes[departedHome](raw); err == nil || !ok || len(homes) != 1 || !homes[0].Removed {
		t.Fatalf("partial result: %s %v", raw, err)
	}
	if strings.Contains(err.Error(), "homes") {
		t.Fatalf("the error text must stay short: %v", err)
	}
	_, _ = b.UserHomes(context.Background(), "u", "restore", ArchiveRef{"a", "x"})
	if body != `{"homes":[{"home":"a","backup":"x"}]}` {
		t.Fatalf("restore body: %s", body)
	}
}

// A console download whose source breaks off is aborted.
func TestUIDownloadAbortsWhenTheGatewayDoes(t *testing.T) {
	f, rec, _ := newHomeUIFixture(t)
	rec.dlResp = adminResp("")
	rec.dlResp.Body = brokenBody{strings.NewReader("half")}
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want http.ErrAbortHandler", r)
		}
	}()
	f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	t.Fatal("the broken download ended cleanly")
}

type brokenBody struct{ r *strings.Reader }

func (b brokenBody) Read(p []byte) (int, error) {
	if b.r.Len() == 0 {
		return 0, errors.New("unexpected EOF")
	}
	return b.r.Read(p)
}
func (brokenBody) Close() error { return nil }
