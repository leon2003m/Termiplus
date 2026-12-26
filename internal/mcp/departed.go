package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Departed users: a user who is disabled in the identity provider (Keycloak),
// or who was known here and has been deleted there, is "departed" from the
// first check that sees it. After MCP_DEPARTED_AFTER the MCP server has the
// gateway archive their homes (a compressed backup each) and delete their
// containers and, where the socket proxy allows it, their homes. When a
// disabled user is enabled again, the homes that were removed are restored from
// the archives recorded here. The record stays until every one of them is
// back; if that cannot be shown, an admin closes it ("resolve"). Admins see and
// drive this with manage_departed. Every action is in the audit log (actor
// "termiplus").

// DepartedEntry is one departed user.
type DepartedEntry struct {
	Subject    string          `json:"subject"`
	Username   string          `json:"username,omitempty"`
	Reason     string          `json:"reason"` // "disabled" or "deleted"
	Since      time.Time       `json:"since"`
	ArchivedAt *time.Time      `json:"archived_at,omitempty"`
	ReturnedAt *time.Time      `json:"returned_at,omitempty"` // enabled again, but not everything is restored
	Result     json.RawMessage `json:"result,omitempty"`      // departedResult: what happened to the homes
	Error      string          `json:"error,omitempty"`       // last failed attempt
}

// departedResult is DepartedEntry.Result: the homes per gateway user id,
// collected over all archive attempts. Nothing removed is ever dropped from it.
type departedResult map[string]*departedHomes

type departedHomes struct {
	Homes []departedHome `json:"homes"`
	// Unconfirmed: an archive attempt ended without a usable answer from the
	// gateway, so a home may be gone without a line in Homes.
	Unconfirmed bool   `json:"unconfirmed,omitempty"`
	Error       string `json:"error,omitempty"` // of the last call for this id
}

// departedHome is the gateway's answer for one home. With Removed it is the
// receipt that the home exists only in Backup, until Restored.
type departedHome struct {
	Home     string `json:"home"`
	Backup   string `json:"backup,omitempty"`
	Removed  bool   `json:"removed"`
	Restored bool   `json:"restored,omitempty"`
	// Incomplete: a restore of Backup did not finish, so a home that exists may
	// be a part of it. Only a restore that succeeds clears it.
	Incomplete bool   `json:"incomplete,omitempty"`
	Created    string `json:"created,omitempty"` // of the archived volume, RFC 3339
	Note       string `json:"note,omitempty"`
}

func (e *DepartedEntry) result() (departedResult, error) {
	r := departedResult{}
	if len(e.Result) == 0 {
		return r, nil
	}
	if err := json.Unmarshal(e.Result, &r); err != nil {
		return nil, fmt.Errorf("the stored result of %s cannot be read: %w", e.Subject, err)
	}
	for id, h := range r {
		switch {
		case h == nil:
			r[id] = &departedHomes{Unconfirmed: true}
		case h.Homes == nil:
			// Written by 1.3 and older, which kept only the error.
			h.Unconfirmed = true
		}
	}
	return r, nil
}

// toRestore returns the removed homes of one id that are not back yet, newest
// archive first: a home that was archived twice gets its latest state.
func (h *departedHomes) toRestore() []ArchiveRef {
	var refs []ArchiveRef
	for _, x := range h.Homes {
		if x.Removed && !x.Restored {
			refs = append(refs, ArchiveRef{Home: x.Home, Backup: x.Backup})
		}
	}
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].Backup > refs[j].Backup })
	return refs
}

// addArchived merges the gateway's answer to an archive call. Receipts of
// removed homes are only added, unless the home turns out never to have been
// removed; of kept homes the latest line is enough.
func (h *departedHomes) addArchived(answer []departedHome) {
	for _, n := range answer {
		h.Homes = slices.DeleteFunc(h.Homes, func(o departedHome) bool {
			return o.Home == n.Home && (!o.Removed || o.Backup == n.Backup || n.sameVolume(o))
		})
		h.Homes = append(h.Homes, n)
	}
}

// sameVolume reports that n is a newer archive of the volume that o archived:
// the volume is older than o. The gateway did not know if it had removed it.
func (n departedHome) sameVolume(o departedHome) bool {
	const layout = "20060102T150405Z" // backup ids start with it
	created, err := time.Parse(time.RFC3339, n.Created)
	if err != nil || len(o.Backup) < len(layout) {
		return false
	}
	archived, err := time.Parse(layout, o.Backup[:len(layout)])
	return err == nil && created.Before(archived)
}

// update changes the entry of subject, with its parsed result, and saves the
// store. If fn or the save fails, the entry stays as it was. A nil entry from
// fn deletes it.
func (s *DepartedStore) update(subject string, fn func(e *DepartedEntry, r departedResult) (*DepartedEntry, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.entries[subject]
	if old == nil {
		return fmt.Errorf("no departed record for %s", subject)
	}
	e := *old
	r, err := e.result()
	if err != nil {
		return err
	}
	n, err := fn(&e, r)
	if err != nil {
		return err
	}
	if n == nil {
		delete(s.entries, subject)
	} else {
		if len(r) > 0 {
			if n.Result, err = json.Marshal(r); err != nil {
				return err
			}
		}
		s.entries[subject] = n
	}
	if err := s.saveLocked(); err != nil {
		s.entries[subject] = old
		return err
	}
	return nil
}

func (s *DepartedStore) get(subject string) (DepartedEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[subject]; e != nil {
		return *e, true
	}
	return DepartedEntry{}, false
}

// DepartedStore keeps departed users in a file.
type DepartedStore struct {
	path string

	mu      sync.Mutex
	entries map[string]*DepartedEntry // by subject
}

// OpenDepartedStore loads path or starts empty.
func OpenDepartedStore(path string) (*DepartedStore, error) {
	s := &DepartedStore{path: path, entries: map[string]*DepartedEntry{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var list []*DepartedEntry
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("departed store %s: %w", path, err)
	}
	for _, e := range list {
		s.entries[e.Subject] = e
	}
	return s, nil
}

func (s *DepartedStore) saveLocked() error {
	list := make([]*DepartedEntry, 0, len(s.entries))
	for _, e := range s.entries {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Subject < list[j].Subject })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, data)
}

func (s *DepartedStore) list() []DepartedEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DepartedEntry, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// departed holds the cleanup's configuration (WithDeparted).
type departed struct {
	store *DepartedStore
	after time.Duration
	now   func() time.Time
	run   sync.Mutex // one check or admin action at a time
}

// WithDeparted enables the departed-user cleanup: homes are archived after
// `after`. It needs the directory (WithDirectory) and a gateway backend.
func (s *Server) WithDeparted(store *DepartedStore, after time.Duration) *Server {
	s.departed = &departed{store: store, after: after, now: time.Now}
	return s
}

// RunDeparted checks every interval until ctx ends.
func (s *Server) RunDeparted(ctx context.Context, interval time.Duration) {
	for {
		if err := s.CheckDeparted(ctx); err != nil {
			log.Printf("departed users: %q", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// gatewayUserIDs are the ids the user's workspaces may be keyed by: the Open
// WebUI user id the plugin reported for the subject, and the subject itself
// (sessions created without the plugin key).
func (s *Server) gatewayUserIDs(subject string) []string {
	ids := []string{subject}
	if s.ids != nil {
		if owui, ok := s.ids.Lookup(subject); ok && owui != subject {
			ids = append([]string{owui}, ids...)
		}
	}
	return ids
}

var systemPrincipal = Principal{UserID: "termiplus", Subject: "system"}

// CheckDeparted runs one round: record newly departed users, restore users
// who came back, and archive those departed for longer than the limit.
func (s *Server) CheckDeparted(ctx context.Context) error {
	d := s.departed
	if d == nil || s.dir == nil {
		return errors.New("departed-user cleanup is not configured")
	}
	hb, err := s.homeBackend()
	if err != nil {
		return err
	}
	d.run.Lock()
	defer d.run.Unlock()
	users, err := s.dir.Users(ctx)
	if err != nil {
		return err // never guess from a partial listing
	}
	// An empty listing is an error of the directory, not everyone leaving. It
	// also hides who is enabled again, so nothing may be archived either.
	if len(users) == 0 {
		return errors.New("the directory returned no users: nothing was changed")
	}
	bySub := map[string]DirUser{}
	for _, u := range users {
		bySub[u.ID] = u
	}
	found, gone, err := s.lookUpMissing(ctx, bySub)
	if err != nil {
		return err
	}
	for _, u := range found {
		users = append(users, u)
		bySub[u.ID] = u
	}
	now := d.now().UTC()

	d.store.mu.Lock()
	changed := false
	var comeBack []string
	for _, u := range users {
		e := d.store.entries[u.ID]
		switch {
		case !u.Enabled && e == nil:
			d.store.entries[u.ID] = &DepartedEntry{Subject: u.ID, Username: u.Username, Reason: "disabled", Since: now}
			changed = true
		case u.Enabled && e != nil && len(e.Result) == 0 && e.ArchivedAt == nil:
			// No archive attempt was made: there is nothing to restore.
			delete(d.store.entries, u.ID)
			changed = true
		case u.Enabled && e != nil:
			if e.ReturnedAt == nil {
				e.ReturnedAt, e.Username = &now, u.Username
				changed = true
			}
			comeBack = append(comeBack, u.ID)
		}
	}
	// Known here, gone there.
	for sub := range gone {
		if d.store.entries[sub] == nil {
			d.store.entries[sub] = &DepartedEntry{Subject: sub, Reason: "deleted", Since: now}
			changed = true
		}
	}
	var due []string
	for sub, e := range d.store.entries {
		u, ok := bySub[sub]
		if !ok && !gone[sub] {
			continue // archived already, or not known if the user is gone
		}
		if u.Enabled {
			continue // back: never archive, whatever is still open
		} else if e.ReturnedAt != nil {
			// Left again before everything was restored: a new departure. What
			// is recorded in Result stays.
			e.Since, e.ReturnedAt, e.ArchivedAt, e.Reason = now, nil, nil, "disabled"
			if !ok {
				e.Reason = "deleted"
			}
			changed = true
		}
		if e.ArchivedAt == nil && now.Sub(e.Since) >= d.after {
			due = append(due, sub)
		}
	}
	if changed {
		if err := d.store.saveLocked(); err != nil {
			d.store.mu.Unlock()
			return err
		}
	}
	d.store.mu.Unlock()

	for _, sub := range comeBack {
		_, _ = s.restoreDeparted(ctx, hb, sub, true, true)
	}
	sort.Strings(due)
	for _, sub := range due {
		_ = s.archiveDeparted(ctx, hb, sub, true)
	}
	return nil
}

// lookUpMissing asks the directory directly for each user that this round may
// act on and that its listing (bySub) lacks: a listing can be incomplete, and
// deleting follows from it. found are users that exist after all, gone those
// that the directory definitely does not have. Who is in neither could not be
// checked and must be left alone.
//
// It fails if more than half of the known subjects without a record are gone. A
// wrong realm looks exactly like that, also with a single known subject.
func (s *Server) lookUpMissing(ctx context.Context, bySub map[string]DirUser) (found []DirUser, gone map[string]bool, err error) {
	gone = map[string]bool{}
	check := func(sub string) {
		if _, ok := bySub[sub]; ok {
			return
		}
		switch u, err := s.dir.User(ctx, sub); {
		case err != nil:
			log.Printf("departed users: %q is not in the listing and could not be looked up, nothing is changed for this user: %q", sub, err)
		case u != nil:
			found = append(found, *u)
		default:
			gone[sub] = true
		}
	}
	if s.ids != nil {
		var known []string // without a record
		for _, sub := range s.ids.Subjects() {
			if _, ok := s.departed.store.get(sub); !ok {
				known = append(known, sub)
			}
		}
		for _, sub := range known {
			check(sub)
			if 2*len(gone) > len(known) {
				return nil, nil, fmt.Errorf("more than half of the %d known users without a record are missing in the directory: nothing was changed. Check the realm (MCP_KC_ADMIN_URL, MCP_KC_REALM)", len(known))
			}
		}
	}
	for _, e := range s.departed.store.list() {
		if e.ArchivedAt == nil || e.ReturnedAt != nil {
			check(e.Subject)
		}
	}
	return found, gone, nil
}

func outcome(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// parseHomes reads the "homes" of a gateway answer. ok is false if there is no
// such list, so it is not known what the call did.
func parseHomes[T any](raw json.RawMessage) (homes []T, ok bool) {
	var a struct {
		Homes []T `json:"homes"`
	}
	if json.Unmarshal(raw, &a) != nil || a.Homes == nil {
		return nil, false
	}
	return a.Homes, true
}

// notRun reports that a failed call cannot have changed anything: the gateway
// was not reached, or it refused the request.
func notRun(err error) bool {
	var ge *gatewayError
	if errors.As(err, &ge) {
		return ge.status >= 400 && ge.status < 500
	}
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial"
}

var errNoAnswer = errors.New("the gateway's answer does not say what happened to the homes")

// archiveDeparted archives the subject's homes now, for every gateway user id,
// and records the result. Each id is marked Unconfirmed on disk before its
// call, so a crash in between does not hide that homes may be gone.
func (s *Server) archiveDeparted(ctx context.Context, hb HomeBackend, subject string, automatic bool) error {
	d := s.departed
	d.store.mu.Lock()
	if d.store.entries[subject] == nil {
		d.store.entries[subject] = &DepartedEntry{Subject: subject, Reason: "admin", Since: d.now().UTC()}
	}
	username := d.store.entries[subject].Username
	d.store.mu.Unlock()

	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, id := range s.gatewayUserIDs(subject) {
		if err := ctx.Err(); err != nil {
			fail(err)
			break
		}
		var before bool
		if err := d.store.update(subject, func(e *DepartedEntry, r departedResult) (*DepartedEntry, error) {
			if r[id] == nil {
				r[id] = &departedHomes{Homes: []departedHome{}}
			}
			before, r[id].Unconfirmed = r[id].Unconfirmed, true
			e.ReturnedAt = nil
			return e, nil
		}); err != nil {
			fail(err)
			break // without a record nothing may be removed
		}
		raw, err := hb.UserHomes(ctx, id, "archive")
		homes, ok := parseHomes[departedHome](raw)
		if err == nil && !ok {
			err = errNoAnswer
		}
		if err != nil {
			fail(err)
		}
		if uerr := d.store.update(subject, func(e *DepartedEntry, r departedResult) (*DepartedEntry, error) {
			r[id].addArchived(homes)
			if ok || notRun(err) {
				r[id].Unconfirmed = before
			}
			if r[id].Error = ""; err != nil {
				r[id].Error = err.Error()
			}
			return e, nil
		}); uerr != nil {
			fail(uerr)
			break
		}
	}
	serr := d.store.update(subject, func(e *DepartedEntry, _ departedResult) (*DepartedEntry, error) {
		if e.Error = ""; firstErr != nil {
			e.Error = firstErr.Error()
		} else {
			t := d.now().UTC()
			e.ArchivedAt = &t
		}
		return e, nil
	})
	if serr != nil {
		fail(serr)
	}
	e, _ := d.store.get(subject)
	s.audit(systemPrincipal, s.findTool("manage_departed"), map[string]any{"action": "archive", "subject": subject, "username": username, "automatic": automatic}, outcome(firstErr), firstErr)
	log.Printf("departed users: archived %q (%q): %q (err %q)", username, subject, e.Result, errText(firstErr))
	return firstErr
}

// incompleteNote is repeated for a home until it is restored or an admin
// resolves the record.
const incompleteNote = "a restore did not finish, so the home may be incomplete; the backup is complete"

// restoreDeparted restores the removed homes of the subject from the archives
// in its record. The record is deleted once every one of them is reported
// restored; otherwise it stays with the reason, and the next round tries again.
// returned: the user is enabled again.
func (s *Server) restoreDeparted(ctx context.Context, hb HomeBackend, subject string, returned, automatic bool) (departedResult, error) {
	d := s.departed
	entry, ok := d.store.get(subject)
	if !ok || (entry.ArchivedAt == nil && len(entry.Result) == 0) {
		return nil, errors.New("no archived homes are recorded for this user: nothing was restored")
	}
	res, err := entry.result()
	var problems []string
	if err != nil {
		problems = append(problems, err.Error())
	}
	ids := make([]string, 0, len(res))
	for id := range res {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		refs := res[id].toRestore()
		if len(refs) > 0 {
			// Marked on disk before the call: without an answer, a home that
			// exists later may be a part of the archive.
			if err := d.store.update(subject, func(e *DepartedEntry, r departedResult) (*DepartedEntry, error) {
				for i, h := range r[id].Homes {
					r[id].Homes[i].Incomplete = h.Incomplete || h.Removed && !h.Restored
				}
				return e, nil
			}); err != nil {
				problems = append(problems, err.Error())
				continue
			}
			raw, err := hb.UserHomes(ctx, id, "restore", refs...)
			type outcome struct {
				ArchiveRef
				Status string `json:"status"`
				Note   string `json:"note"`
			}
			answer, known := parseHomes[outcome](raw)
			reported, incomplete := map[ArchiveRef]outcome{}, map[ArchiveRef]bool{}
			for _, o := range answer {
				reported[o.ArchiveRef] = o
			}
			for i, h := range res[id].Homes {
				if !h.Removed || h.Restored {
					continue
				}
				o := reported[ArchiveRef{h.Home, h.Backup}]
				switch {
				case o.Status == "restored":
					res[id].Homes[i].Restored, res[id].Homes[i].Incomplete = true, false
				case o.Status == "incomplete", !known && !notRun(err):
					res[id].Homes[i].Incomplete = true
				}
				incomplete[ArchiveRef{h.Home, h.Backup}] = res[id].Homes[i].Incomplete
			}
			switch {
			case err != nil && !known:
				problems = append(problems, clientError("restore departed", id, err))
			case !known:
				problems = append(problems, errNoAnswer.Error())
			}
			for _, ref := range refs {
				if o := reported[ref]; o.Status != "restored" && (known || incomplete[ref]) {
					note := o.Note
					switch {
					case incomplete[ref]:
						note = incompleteNote
						if o.Status == "failed" {
							note += "; now: " + o.Note
						}
					case note == "":
						note = "not restored"
					}
					problems = append(problems, fmt.Sprintf("home %s (backup %s): %s", ref.Home, ref.Backup, note))
				}
			}
			// Saved per id: a crash must not lose what is back already.
			homes := res[id].Homes
			if err := d.store.update(subject, func(e *DepartedEntry, r departedResult) (*DepartedEntry, error) {
				r[id].Homes = homes
				return e, nil
			}); err != nil {
				problems = append(problems, err.Error())
			}
		}
		if res[id].Unconfirmed {
			problems = append(problems, "an archive attempt for user id "+id+" ended without an answer from the gateway: check the archived backups")
		}
	}
	err = nil
	if len(problems) > 0 {
		err = errors.New("not everything is restored: " + strings.Join(problems, "; "))
	}
	if serr := d.store.update(subject, func(e *DepartedEntry, _ departedResult) (*DepartedEntry, error) {
		if err == nil {
			return nil, nil
		}
		if e.Error = err.Error(); returned && e.ReturnedAt == nil {
			now := d.now().UTC()
			e.ReturnedAt = &now
		}
		return e, nil
	}); serr != nil && err == nil {
		err = serr
	}
	// An open record is tried every round; the same failure is audited once.
	if err == nil || !automatic || err.Error() != entry.Error {
		s.audit(systemPrincipal, s.findTool("manage_departed"), map[string]any{"action": "restore", "subject": subject, "username": entry.Username, "automatic": automatic}, outcome(err), err)
	}
	log.Printf("departed users: restore %q (%q): err %q", entry.Username, subject, errText(err))
	return res, err
}

func (s *Server) manageDeparted(ctx context.Context, p Principal, args map[string]any) (any, error) {
	d := s.departed
	if d == nil || s.dir == nil {
		return nil, errors.New("the departed-user cleanup is not configured on this server (MCP_DEPARTED_AFTER, user management)")
	}
	action := argString(args, "action")
	if action == "list" {
		return map[string]any{"departed": d.store.list(), "archive_after": d.after.String()}, nil
	}
	hb, err := s.homeBackend()
	if err != nil {
		return nil, err
	}
	// A round can hold the lock for hours: look the user up only after it.
	d.run.Lock()
	defer d.run.Unlock()
	u, err := s.findUser(ctx, argString(args, "username"))
	if err != nil {
		return nil, err
	}
	switch action {
	case "archive":
		if u.Enabled {
			return nil, fmt.Errorf("%s is still enabled: disable the user in the identity provider first", u.Username)
		}
		if err := s.archiveDeparted(ctx, hb, u.ID, false); err != nil {
			return nil, err
		}
	case "restore":
		res, err := s.restoreDeparted(ctx, hb, u.ID, u.Enabled, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{"username": u.Username, "restored": res}, nil
	case "resolve":
		return s.resolveDeparted(u)
	default:
		return nil, errDepartedAction
	}
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	return d.store.entries[u.ID], nil
}

// resolveDeparted closes the record of a returned user whose homes could not
// all be restored, after an admin has checked them. It changes no home and no
// backup.
func (s *Server) resolveDeparted(u *DirUser) (any, error) {
	d := s.departed
	if !u.Enabled {
		return nil, fmt.Errorf("%s is not enabled: only the record of a user who is back can be resolved", u.Username)
	}
	e, ok := d.store.get(u.ID)
	if !ok || e.ReturnedAt == nil {
		return nil, fmt.Errorf("%s has no failed restore to resolve: run the restore first", u.Username)
	}
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	old := d.store.entries[u.ID]
	delete(d.store.entries, u.ID)
	if err := d.store.saveLocked(); err != nil {
		d.store.entries[u.ID] = old
		return nil, err
	}
	// The archive ids leave the store here; the log keeps them.
	log.Printf("departed users: record of %q (%q) resolved by an admin: %q (err %q)", u.Username, u.ID, e.Result, e.Error)
	return map[string]any{"username": u.Username, "resolved": true, "record": e}, nil
}

var errDepartedAction = errors.New(`action must be "list", "archive", "restore" or "resolve"`)

func (s *Server) departedTools() []tool {
	return []tool{{
		name:        "manage_departed",
		description: "Departed users (disabled or deleted in the identity provider) and their archived homes (admin): \"list\" them, \"archive\" a disabled user's homes now (username), \"restore\" the homes recorded for a user (username), or \"resolve\": close the record of a user who is back after you checked their homes (username). Archiving, restoring and resolving require the termiplus-admin role and explicit human confirmation.",
		inputSchema: `{"type":"object","properties":{"action":{"type":"string","enum":["list","archive","restore","resolve"]},"username":{"type":"string"}},"required":["action"],"additionalProperties":true}`,
		destructive: true,
		gate: func(p Principal, args map[string]any) (bool, error) {
			if !p.HasRole(RoleAdmin) {
				return false, fmt.Errorf("departed users require the %s role", RoleAdmin)
			}
			switch argString(args, "action") {
			case "list":
				return false, nil
			case "archive", "restore", "resolve":
				return true, nil
			}
			return false, errDepartedAction
		},
		handle: s.manageDeparted,
	}}
}

// errText is err's message, or "none", for logs that report success too.
func errText(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}
