package gateway

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
)

// Control-API operations on a user's workspaces and homes (alpha, driven by
// the MCP server): reset a workspace, download a home, snapshots of a home,
// and archiving / restoring all homes of a departed user. They build on the
// home archive engine in homes.go and the backup store in backups.go.

var (
	errNoBackups     = errors.New("backups are not configured on this gateway (no BACKUP_DIR)")
	errNotPersistent = errors.New("temporary workspaces have no home")
	// errBadBackup: a stored backup failed the check before a restore.
	errBadBackup = errors.New("damaged or unreadable backup")
	// errHomeRemoveOff: the factory reset needs the socket proxy to allow
	// deleting a home volume, which is off unless ALLOW_HOME_REMOVE=1.
	errHomeRemoveOff = errors.New("factory reset is disabled on this deployment (ALLOW_HOME_REMOVE is not set to 1); nothing was changed")
	// errHomeRemoveDenied: the gateway believed the removal was allowed but the
	// proxy refused it (the two ALLOW_HOME_REMOVE settings disagree).
	errHomeRemoveDenied = errors.New("factory reset is disabled on this deployment (ALLOW_HOME_REMOVE): the socket proxy refused to delete the home; the home was not wiped and your workspaces were started again")
)

// homeNames returns the homes used by persistent policies, sorted.
func (m *manager) homeNames() []string {
	seen := map[string]bool{}
	for name, p := range m.policies {
		if !p.ephemeral() {
			seen[homeOf(name, p)] = true
		}
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// workspaceHome returns the home of a persistent workspace (policy).
func (g *Gateway) workspaceHome(ws string) (string, error) {
	pol, ok := g.cfg.Policies[ws]
	switch {
	case !ok:
		return "", errUnknownWorkspace
	case pol.ephemeral():
		return "", errNotPersistent
	}
	return homeOf(ws, pol), nil
}

var errUnknownWorkspace = errors.New("unknown workspace")

// reset deletes one of the user's containers so its workspace starts from a
// fresh container: a persistent workspace keeps its home and is started again
// right away, an ephemeral sandbox is just gone.
func (g *Gateway) reset(ctx context.Context, userID, name string) (*sessionInfo, error) {
	if !naming.IsManagedContainer(name) {
		return nil, errNoSession
	}
	ct, err := g.mgr.docker.Inspect(ctx, name)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return nil, errNoSession
	case err != nil:
		return nil, err
	case ct.Config.Labels[naming.LabelUser] != userID:
		return nil, errNoSession
	}
	ws := ct.Config.Labels[naming.LabelPolicy]
	if err := g.mgr.remove(ctx, userID, name); err != nil {
		return nil, err
	}
	pol, ok := g.cfg.Policies[ws]
	if !ok || pol.ephemeral() {
		return nil, nil
	}
	inst, err := g.mgr.ensure(ctx, userID, "", ws, pol)
	if err != nil {
		return nil, err
	}
	s := g.mgr.withActivity(sessionInfo{ID: inst.name, Workspace: ws, Persistent: true, Running: true, TerminalPath: "/p/" + ws + "/"}, pol)
	return &s, nil
}

// wipeHome is the factory reset: it takes a mandatory snapshot of the home of
// the persistent workspace behind container name, then deletes the home volume
// and starts a fresh container on a new, empty home. It fails closed: when the
// snapshot cannot be taken (including backups not configured) nothing is
// removed. Returns the new session and the snapshot taken.
func (g *Gateway) wipeHome(ctx context.Context, userID, name string) (*sessionInfo, Backup, error) {
	if !naming.IsManagedContainer(name) {
		return nil, Backup{}, errNoSession
	}
	ct, err := g.mgr.docker.Inspect(ctx, name)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return nil, Backup{}, errNoSession
	case err != nil:
		return nil, Backup{}, err
	case ct.Config.Labels[naming.LabelUser] != userID:
		return nil, Backup{}, errNoSession
	}
	ws := ct.Config.Labels[naming.LabelPolicy]
	home, err := g.workspaceHome(ws)
	if err != nil {
		return nil, Backup{}, err
	}
	pol := g.cfg.Policies[ws]
	// Without ALLOW_HOME_REMOVE the proxy would refuse the volume removal only
	// after the workspaces were stopped and a snapshot (using up one of the
	// retention slots) was taken: refuse before any of that.
	if !g.cfg.AllowHomeRemove {
		return nil, Backup{}, errHomeRemoveOff
	}
	// Check what is known up front, before any workspace is stopped: a refused
	// wipe must not cost the user their running sessions.
	if g.backups == nil {
		return nil, Backup{}, fmt.Errorf("home not wiped, the mandatory snapshot failed: %w", errNoBackups)
	}
	if _, err := g.mgr.ownedVolume(ctx, userID, home); err != nil {
		return nil, Backup{}, err
	}
	if g.backups.wouldPrune(naming.Volume(userID, home), "") {
		return nil, Backup{}, fmt.Errorf("home not wiped, the mandatory snapshot failed: %w", errWouldPrune)
	}
	// The mandatory snapshot must be a CONSISTENT recovery point, since the
	// home is about to be destroyed: a half-written export is worse than none.
	// lockHomeTracked stops every container on the home, and its locks are held
	// until the home is gone, so nothing starts and writes between the snapshot
	// and the removal. If anything fails from here on, the workspaces that were
	// running are started again.
	unlock, stopped, err := g.mgr.lockHomeTracked(ctx, userID, home)
	if err != nil {
		g.mgr.restartPolicies(ctx, userID, stopped)
		return nil, Backup{}, err
	}
	snap, serr := g.snapshot(ctx, userID, ws, "")
	if serr == nil {
		err = g.mgr.removeHomeLocked(ctx, userID, home)
	}
	unlock() // restartPolicies and ensure take the locks themselves
	if serr != nil {
		g.mgr.restartPolicies(ctx, userID, stopped)
		return nil, Backup{}, fmt.Errorf("home not wiped, the mandatory snapshot failed: %w", serr)
	}
	if err != nil {
		g.mgr.restartPolicies(ctx, userID, stopped)
		if errors.Is(err, dockerapi.ErrForbidden) {
			// The proxy's setting differs from the gateway's. The snapshot
			// taken above stays (it counts against the retention limit) and
			// is returned so the caller can name it.
			log.Printf("wipe home %q/%q: the socket proxy denied the volume removal (ALLOW_HOME_REMOVE differs between gateway and proxy); snapshot %q was kept: %q", userID, home, snap.ID, err)
			return nil, snap, errHomeRemoveDenied
		}
		return nil, snap, err
	}
	inst, err := g.mgr.ensure(ctx, userID, "", ws, pol)
	if err != nil {
		return nil, snap, err
	}
	s := g.mgr.withActivity(sessionInfo{ID: inst.name, Workspace: ws, Persistent: true, Running: true, TerminalPath: "/p/" + ws + "/"}, pol)
	return &s, snap, nil
}

func (g *Gateway) snapshot(ctx context.Context, userID, ws, prune string) (Backup, error) {
	if g.backups == nil {
		return Backup{}, errNoBackups
	}
	home, err := g.workspaceHome(ws)
	if err != nil {
		return Backup{}, err
	}
	if _, err := g.mgr.ownedVolume(ctx, userID, home); err != nil {
		return Backup{}, err
	}
	return g.backups.create(kindSnapshot, naming.Volume(userID, home), prune, func(w io.Writer) error {
		return g.mgr.exportBackup(ctx, userID, home, w)
	})
}

// restoreBackup extracts one stored backup into the user's home. It returns the
// policies whose running workspace it stopped (see importHome). The whole file
// is checked first: a backup that is damaged, too large or holds an entry that
// cannot be restored changes nothing and stops no workspace. onlyAbsent: see
// putHome.
func (g *Gateway) restoreBackup(ctx context.Context, userID, home, kind, id string, onlyAbsent bool) ([]string, error) {
	f, err := g.backups.open(kind, naming.Volume(userID, home), id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBadBackup, err)
	}
	limit := g.mgr.snapshotStreamMax()
	var ue *unrestorableError
	// This reads to the end of the file, where gzip checks its checksum.
	switch err := copyBackup(io.Discard, zr, limit); {
	case errors.Is(err, errExportTooLarge):
		return nil, errSnapshotTooLarge
	case errors.As(err, &ue):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errBadBackup, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := zr.Reset(f); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadBackup, err)
	}
	// A gzip bomb must not fill the home volume or hold the helper for long:
	// the decompressed stream has the same cap as an export.
	return g.mgr.putHome(ctx, userID, home, &limitedReader{r: zr, n: limit}, onlyAbsent)
}

// restoreErrorText is the user-safe text for a failed restore of backup id.
func restoreErrorText(err error, id string) string {
	var ue *unrestorableError
	switch {
	case errors.Is(err, errHomeIncomplete):
		return fmt.Sprintf("the restore of backup %s failed: %s. The backup is kept", id, errHomeIncomplete)
	case errors.Is(err, errPartialRestore) && errors.Is(err, errNewHomeRemoved):
		return fmt.Sprintf("the restore of backup %s stopped partway: %s. The backup is kept; restore it again", id, errNewHomeRemoved)
	case errors.Is(err, errPartialRestore):
		return fmt.Sprintf("the restore of backup %s stopped partway: %s. The backup is kept; restore it again", id, errPartialRestore)
	case errors.Is(err, errNoBackup):
		return "backup " + id + " does not exist"
	case errors.Is(err, errSnapshotTooLarge):
		return errSnapshotTooLarge.Error() + "; the home was not changed"
	case errors.As(err, &ue):
		return ue.Error() + "; the home was not changed"
	case errors.Is(err, errBadBackup):
		return "backup " + id + " is damaged or cannot be read; the home was not changed"
	}
	return errInternalText
}

// ArchivedHome is the outcome for one home in archiveUser. The MCP server keeps
// those with Removed as receipts and sends them back to restore the homes.
type ArchivedHome struct {
	Home    string `json:"home"`
	Backup  string `json:"backup,omitempty"`
	Removed bool   `json:"removed"` // the home volume was deleted, or may have been
	// Created is when Docker created the archived volume (RFC 3339). It shows
	// that an older archive with Removed is of this same volume, which was
	// therefore never deleted.
	Created string `json:"created,omitempty"`
	Note    string `json:"note,omitempty"`
}

// archiveUser stores every home of the user as an archived backup, then
// deletes all their containers and, where the socket proxy allows it
// (ALLOW_HOME_REMOVE=1), the homes. A home whose backup fails is left alone,
// with its (stopped) containers.
// One failure does not stop the rest: the error joins all of them. The result
// is never nil, also with an error: it lists what was done.
func (g *Gateway) archiveUser(ctx context.Context, userID string) ([]ArchivedHome, error) {
	out := []ArchivedHome{}
	if g.backups == nil {
		return out, errNoBackups
	}
	var errs []error
	failed := map[string]bool{} // homes without a backup: they and their containers stay
	for _, home := range g.mgr.homeNames() {
		if _, err := g.mgr.ownedVolume(ctx, userID, home); errors.Is(err, errNoHome) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("archive home %s: %w", home, err))
			failed[home] = true
			continue
		}
		res, err := g.archiveHome(ctx, userID, home)
		if err != nil {
			errs = append(errs, fmt.Errorf("archive home %s: %w", home, err))
		}
		if res == nil {
			failed[home] = true
			continue
		}
		out = append(out, *res)
	}
	// Ephemeral sandboxes and anything else of the user.
	list, err := g.mgr.listUser(ctx, userID)
	if err != nil {
		errs = append(errs, err)
	}
	for _, s := range list {
		if home, err := g.workspaceHome(s.Workspace); err == nil && failed[home] {
			continue
		}
		if err := g.mgr.remove(ctx, userID, s.ID); err != nil && !errors.Is(err, errNoSession) {
			errs = append(errs, fmt.Errorf("remove %s: %w", s.ID, err))
		}
	}
	return out, errors.Join(errs...)
}

// errRemovalUnknown: a home is archived, but its removal had no clear outcome.
var errRemovalUnknown = errors.New("a home is archived, but it is not known if it was removed")

// archiveHome archives and removes one home. It stops the home's workspaces
// first and holds their locks until the home is gone, so the archive holds
// everything that was written. After a failed backup the workspaces stay
// stopped (the user has left); they start on their next use.
//
// Once the backup is stored there is a result, also with an error: it is the
// only record of the backup. A home counts as kept only if Docker or the proxy
// refused the removal and the volume is still there. After a timeout or a lost
// answer Docker may still delete it, so it counts as removed, with
// errRemovalUnknown.
func (g *Gateway) archiveHome(ctx context.Context, userID, home string) (*ArchivedHome, error) {
	unlock, _, err := g.mgr.lockHomeTracked(ctx, userID, home)
	if err != nil {
		return nil, err
	}
	defer unlock()
	vol, err := g.mgr.docker.InspectVolume(ctx, naming.Volume(userID, home))
	if err != nil {
		return nil, fmt.Errorf("inspect volume: %w", err)
	}
	b, err := g.backups.create(kindArchived, naming.Volume(userID, home), "", func(w io.Writer) error {
		return g.mgr.exportBackup(ctx, userID, home, w)
	})
	if err != nil {
		return nil, err
	}
	res := &ArchivedHome{Home: home, Backup: b.ID, Removed: true, Created: vol.CreatedAt}
	err = g.mgr.removeHomeLocked(ctx, userID, home)
	if err == nil {
		return res, nil
	}
	log.Printf("archive %q/%q: %q", userID, home, err)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, verr := g.mgr.ownedVolume(cctx, userID, home)
	switch {
	case errors.Is(verr, errNoHome):
		return res, nil // deleted, only the answer was lost
	case verr == nil && errors.Is(err, dockerapi.ErrRefused):
		res.Removed = false
		res.Note = "archived, but the home was kept: " + errInternalText
		return res, nil
	}
	res.Note = "archived, but it is not known if the home was removed: " + errInternalText
	return res, fmt.Errorf("%w: %w", errRemovalUnknown, err)
}

// ArchiveRef names one archived backup of one home, as archiveUser reported it.
type ArchiveRef struct {
	Home   string `json:"home"`
	Backup string `json:"backup"`
}

// RestoredHome is the outcome for one home in restoreUser.
type RestoredHome struct {
	Home   string `json:"home"`
	Backup string `json:"backup"`
	Status string `json:"status"` // restored, kept, incomplete or failed
	Note   string `json:"note,omitempty"`
}

const (
	homeRestored   = "restored"
	homeKept       = "kept"       // the home exists: nothing was written
	homeIncomplete = "incomplete" // this restore created the home, could not fill it and could not remove it
	homeFailed     = "failed"     // the home does not exist, or was not changed
)

// restoreUser puts the given archived backups back, in order. It writes only
// homes that do not exist: an existing home may hold newer files. Every item
// is tried and reported; the error is the first failure.
func (g *Gateway) restoreUser(ctx context.Context, userID string, refs []ArchiveRef) ([]RestoredHome, error) {
	out := []RestoredHome{}
	if g.backups == nil {
		return out, errNoBackups
	}
	var firstErr error
	for _, ref := range refs {
		res := RestoredHome{Home: ref.Home, Backup: ref.Backup, Status: homeRestored}
		if err := g.restoreArchived(ctx, userID, ref); errors.Is(err, errHomeExists) {
			res.Status, res.Note = homeKept, errHomeExists.Error()+" and was not changed"
		} else if err != nil {
			log.Printf("restore %q/%q from %q: %q", userID, ref.Home, ref.Backup, err)
			res.Status, res.Note = homeFailed, restoreErrorText(err, ref.Backup)
			if errors.Is(err, errHomeIncomplete) {
				res.Status = homeIncomplete
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("restore home %s: %w", ref.Home, err)
			}
		}
		out = append(out, res)
	}
	return out, firstErr
}

func (g *Gateway) restoreArchived(ctx context.Context, userID string, ref ArchiveRef) error {
	if len(g.mgr.policiesForHome(ref.Home)) == 0 {
		return fmt.Errorf("no persistent policy uses home %q", ref.Home)
	}
	// An early check only, to skip reading the archive; putHome decides.
	if _, err := g.mgr.ownedVolume(ctx, userID, ref.Home); err == nil {
		return errHomeExists
	}
	// A departed user's workspaces are not started again.
	_, err := g.restoreBackup(ctx, userID, ref.Home, kindArchived, ref.Backup, true)
	return err
}

// serveHomeControl handles the control-API paths below workspaces/<ws>/home/:
//
//	GET    archive                    the current home as a tar
//	GET    snapshots                  list
//	POST   snapshots                  create (at the limit ?prune=<id> names the newest one to delete)
//	GET    snapshots/<id>             download (.tar.gz)
//	POST   snapshots/<id>/restore     restore (stops the workspaces of the home)
//	DELETE snapshots/<id>             delete
func (g *Gateway) serveHomeControl(w http.ResponseWriter, r *http.Request, userID, ws, rest string) {
	home, err := g.workspaceHome(ws)
	if err != nil {
		httpError(w, http.StatusNotFound, err.Error())
		return
	}
	volume := naming.Volume(userID, home)
	parts := strings.Split(rest, "/")
	var unrestorable *unrestorableError
	switch {
	case rest == "archive" && r.Method == http.MethodGet:
		g.exportHome(w, r, userID, home)
	case rest == "archive":
		methodNotAllowed(w, "GET")
	case g.backups == nil:
		httpError(w, http.StatusNotFound, errNoBackups.Error())
	case !g.snapshotOwnerOK(w, r, userID, home, rest):
		// Answered by snapshotOwnerOK.
	case rest == "snapshots" && r.Method == http.MethodGet:
		list, err := g.backups.list(kindSnapshot, volume)
		if err != nil {
			httpError(w, http.StatusInternalServerError, "could not list snapshots")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"home": home, "snapshots": list, "keep": g.backups.keep})
	case rest == "snapshots" && r.Method == http.MethodPost:
		b, err := g.snapshot(r.Context(), userID, ws, r.URL.Query().Get("prune"))
		switch {
		case errors.Is(err, errWouldPrune):
			log.Printf("snapshot %q/%q: %q", userID, home, err)
			httpError(w, http.StatusConflict, err.Error())
		case errors.Is(err, errNoHome):
			httpError(w, http.StatusNotFound, "this workspace has no home yet: start it once")
		case errors.Is(err, errExportTooLarge):
			log.Printf("snapshot %q/%q: %q", userID, home, err)
			httpError(w, http.StatusRequestEntityTooLarge, "the home is larger than the export limit (EXPORT_MAX_BYTES); large sparse files count at their full size")
		case errors.Is(err, errExportBusy):
			httpError(w, http.StatusTooManyRequests, errExportBusy.Error())
		case errors.As(err, &unrestorable):
			log.Printf("snapshot %q/%q: %q", userID, home, err)
			httpError(w, http.StatusUnprocessableEntity, "no snapshot was taken: "+unrestorable.Error())
		case err != nil:
			log.Printf("snapshot %q/%q: %q", userID, home, err)
			httpError(w, http.StatusBadGateway, "could not take the snapshot")
		default:
			log.Printf("snapshot %q of %q/%q", b.ID, userID, home)
			writeJSON(w, http.StatusCreated, b)
		}
	case rest == "snapshots":
		methodNotAllowed(w, "GET, POST")
	case len(parts) == 2 && parts[0] == "snapshots" && r.Method == http.MethodGet:
		f, err := g.backups.open(kindSnapshot, volume, parts[1])
		if err != nil {
			httpError(w, http.StatusNotFound, "no such snapshot")
			return
		}
		defer f.Close()
		if fi, err := f.Stat(); err != nil || fi.Size() > g.mgr.snapshotStreamMax() {
			httpError(w, http.StatusRequestEntityTooLarge, errSnapshotTooLarge.Error())
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="home-%s-%s.tar.gz"`, home, parts[1]))
		if _, err := io.Copy(w, io.LimitReader(f, g.mgr.snapshotStreamMax())); err != nil {
			// The status is sent: only an aborted connection shows the failure.
			log.Printf("download snapshot %q of %q/%q: %q (connection aborted)", parts[1], userID, home, err)
			panic(http.ErrAbortHandler)
		}
	case len(parts) == 2 && parts[0] == "snapshots" && r.Method == http.MethodDelete:
		if err := g.backups.remove(kindSnapshot, volume, parts[1]); err != nil {
			httpError(w, http.StatusNotFound, "no such snapshot")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "snapshots" && parts[2] == "restore" && r.Method == http.MethodPost:
		stopped, err := g.restoreBackup(r.Context(), userID, home, kindSnapshot, parts[1], false)
		// Start again what this restore stopped, also after a failure, and
		// nothing else: the user may not be allowed to start a workspace.
		restarted := true
		for _, p := range stopped {
			if !g.mgr.gone(r.Context(), userID, p) && !g.mgr.restartPolicies(r.Context(), userID, []string{p}) {
				restarted = false
			}
		}
		switch {
		case errors.Is(err, errNoBackup):
			httpError(w, http.StatusNotFound, "no such snapshot")
		case errors.Is(err, errSnapshotTooLarge):
			httpError(w, http.StatusRequestEntityTooLarge, errSnapshotTooLarge.Error())
		case err != nil:
			log.Printf("restore %q of %q/%q: %q", parts[1], userID, home, err)
			httpError(w, http.StatusBadGateway, "could not restore the snapshot: "+restoreErrorText(err, parts[1]))
		default:
			log.Printf("restored snapshot %q of %q/%q", parts[1], userID, home)
			res := map[string]any{"restored": parts[1], "home": home}
			if len(stopped) > 0 {
				res["restarted"] = restarted
			}
			writeJSON(w, http.StatusOK, res)
		}
	default:
		httpError(w, http.StatusNotFound, "not found")
	}
}

// snapshotOwnerOK refuses reading or deleting stored snapshots while the
// home they are filed under belongs to another user. Taking and restoring a
// snapshot check the owner themselves (snapshot, importHome).
func (g *Gateway) snapshotOwnerOK(w http.ResponseWriter, r *http.Request, userID, home, rest string) bool {
	if rest != "snapshots" && !strings.HasPrefix(rest, "snapshots/") {
		return true
	}
	err := g.mgr.checkHomeOwner(r.Context(), userID, home)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errForeignHome):
		log.Printf("snapshots %q/%q: %q", userID, home, err)
		httpError(w, http.StatusNotFound, "not found")
	default:
		log.Printf("snapshots %q/%q: %q", userID, home, err)
		httpError(w, http.StatusBadGateway, "could not check the home")
	}
	return false
}
