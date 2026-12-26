package gateway

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"termiplus/internal/dockerapi"
	"termiplus/internal/hometar"
	"termiplus/internal/naming"
)

// Home archives: read a user's home volume as a tar, write one back, or
// delete the home. All file access goes through an archive helper container
// (naming.Archive) that mounts only that volume and is never started; the
// socket proxy allows archive calls on helpers only and refuses to start them.
// Workspace containers are never touched by an archive call, so a process in
// a running workspace cannot interfere with the copy.

const storageArchive = "archive" // LabelStorage of archive helpers

var (
	errNoHome      = errors.New("no such home")
	errForeignHome = errors.New("belongs to another user")
	errHomeExists  = errors.New("the home exists already")
	// errPartialRestore: an extraction began and failed.
	errPartialRestore = errors.New("the home may hold a mix of old and restored files")
	// errNewHomeRemoved: a restore failed, and the home that it had created is
	// gone again.
	errNewHomeRemoved = errors.New("the new home was removed again")
	// errHomeIncomplete: a restore failed, and the home that it had created
	// could not be removed, or it is not known if it was.
	errHomeIncomplete = errors.New("the new home is incomplete and could not be removed")
)

// homeOf returns the home volume name part of a persistent policy.
func homeOf(policyName string, pol Policy) string {
	if pol.Home != "" {
		return pol.Home
	}
	return policyName
}

// policiesForHome returns the persistent policies sharing home, sorted.
func (m *manager) policiesForHome(home string) []string {
	var out []string
	for name, p := range m.policies {
		if !p.ephemeral() && homeOf(name, p) == home {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ownedVolume checks that the user's home volume exists and is theirs.
func (m *manager) ownedVolume(ctx context.Context, userID, home string) (string, error) {
	volume := naming.Volume(userID, home)
	v, err := m.docker.InspectVolume(ctx, volume)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return "", errNoHome
	case err != nil:
		return "", fmt.Errorf("inspect volume: %w", err)
	case v.Labels[naming.LabelUser] != userID:
		return "", fmt.Errorf("volume %s %w", volume, errForeignHome)
	}
	return volume, nil
}

// checkHomeOwner fails if the user's home volume exists with another owner's
// label. Backups are filed under the volume name, which is a hash of the user
// id, so a home owned by someone else means its backups may be theirs too.
// An absent home passes: its snapshots stay reachable after the volume is
// gone.
func (m *manager) checkHomeOwner(ctx context.Context, userID, home string) error {
	if _, err := m.ownedVolume(ctx, userID, home); err != nil && !errors.Is(err, errNoHome) {
		return err
	}
	return nil
}

// withHelper creates the archive helper for the user's existing home, runs fn
// with its name and removes the helper again.
func (m *manager) withHelper(ctx context.Context, userID, home string, fn func(helper string) error) error {
	volume, err := m.ownedVolume(ctx, userID, home)
	if err != nil {
		return err
	}
	pols := m.policiesForHome(home)
	if len(pols) == 0 {
		return fmt.Errorf("no persistent policy uses home %q", home)
	}
	pol := m.policies[pols[0]]
	helper := naming.Archive(userID, home)
	// One helper per home at a time: a second export or import of the same
	// home waits instead of replacing the helper under the first.
	release, err := m.lockHelper(ctx, helper)
	if err != nil {
		return err
	}
	defer release()
	// A helper left over from an interrupted run is replaced.
	if err := m.docker.Remove(ctx, helper); err != nil {
		return fmt.Errorf("remove old helper: %w", err)
	}
	spec := map[string]any{
		"Image":  m.imageFor(pol),
		"Labels": map[string]string{naming.LabelUser: userID, naming.LabelPolicy: pols[0], naming.LabelStorage: storageArchive},
		"HostConfig": map[string]any{
			"Runtime":     pol.Runtime,
			"NetworkMode": m.network,
			"Memory":      pol.MemoryMB << 20,
			"NanoCpus":    int64(pol.CPUs * 1e9),
			"PidsLimit":   pol.Pids,
			"Mounts":      []map[string]any{{"Type": "volume", "Source": volume, "Target": naming.HomeDir}},
		},
	}
	if err := m.docker.Create(ctx, helper, spec); err != nil {
		return fmt.Errorf("create archive helper: %w", err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := m.docker.Remove(rctx, helper); err != nil {
			log.Printf("remove archive helper %q: %q", helper, err)
		}
	}()
	return fn(helper)
}

// exportHome writes the user's home as a tar to w. Entries start with
// "user/", as Docker names them. Running workspaces keep running; files they
// change during the copy may be caught half-written.
//
// Every export, whoever asks for it (download, snapshot, departed-user
// archive), has the gateway's deadline, waits for one of a few global slots
// and stops at the byte cap (exportLimits).
func (m *manager) exportHome(ctx context.Context, userID, home string, w io.Writer) error {
	return m.export(ctx, userID, home, w, copyHomeArchive, m.exportLimits.maxBytes)
}

// exportBackup is exportHome for a backup that is stored: it refuses a home
// that restoreBackup could not put back (copyBackup, snapshotStreamMax).
func (m *manager) exportBackup(ctx context.Context, userID, home string, w io.Writer) error {
	return m.export(ctx, userID, home, w, copyBackup, m.snapshotStreamMax())
}

func (m *manager) export(ctx context.Context, userID, home string, w io.Writer, copyTar func(io.Writer, io.Reader, int64) error, maxBytes int64) error {
	lim := &m.exportLimits
	if lim.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, lim.timeout)
		defer cancel()
	}
	// Charge one operation per principal before taking a global slot. Queued
	// exports for the same helper/home must not consume every shared slot.
	lim.mu.Lock()
	if lim.users == nil {
		lim.users = make(map[string]bool)
	}
	if lim.users[userID] {
		lim.mu.Unlock()
		return errExportBusy
	}
	lim.users[userID] = true
	lim.mu.Unlock()
	defer func() {
		lim.mu.Lock()
		delete(lim.users, userID)
		lim.mu.Unlock()
	}()
	if lim.slots != nil {
		select {
		case lim.slots <- struct{}{}:
			defer func() { <-lim.slots }()
		case <-ctx.Done():
			return fmt.Errorf("too many home exports at once: %w", ctx.Err())
		}
	}
	return m.withHelper(ctx, userID, home, func(helper string) error {
		rc, err := m.docker.GetHomeArchive(ctx, helper)
		if err != nil {
			return err
		}
		defer rc.Close()
		// A client that reads slowly or stops reading would otherwise hold the
		// helper lock, an export slot and the per-user flag until the absolute
		// ExportTimeout (2h). Bound the stall with an idle deadline: each write
		// must make progress within lim.idle (security audit run 4).
		dst := w
		if dw, ok := w.(deadlineWriter); ok {
			absD, hasAbs := ctx.Deadline()
			if hasAbs {
				_ = dw.SetWriteDeadline(absD)
			}
			if lim.idle > 0 {
				dst = &idleDeadlineWriter{w: w, dw: dw, idle: lim.idle, max: absD, hasMax: hasAbs}
			}
		}
		return copyTar(dst, rc, maxBytes)
	})
}

// copyHomeArchive keeps Docker's tar byte-for-byte, but refuses one that is
// incomplete, and rejects an oversized member at its header, before Docker
// streams a sparse file's expanded holes. The writer also counts headers,
// padding and trailing bytes against the cap (0: none).
// No Docker exec endpoint or running privileged backup helper is needed.
func copyHomeArchive(w io.Writer, r io.Reader, maxBytes int64) error {
	return copyArchive(w, r, maxBytes, func(*tar.Header) error { return nil })
}

// copyBackup is copyHomeArchive that also refuses entries that a restore
// cannot write back.
func copyBackup(w io.Writer, r io.Reader, maxBytes int64) error {
	var rules hometar.Checker
	return copyArchive(w, r, maxBytes, func(h *tar.Header) error { return checkRestorable(&rules, *h) })
}

func copyArchive(w io.Writer, r io.Reader, maxBytes int64, check func(*tar.Header) error) error {
	if maxBytes <= 0 {
		maxBytes = math.MaxInt64
	}
	cw := &archiveLimitWriter{w: w, remaining: maxBytes}
	tr := tar.NewReader(hometar.NeedMore(io.TeeReader(r, cw)))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			// tar.Reader stops at the end marker. Preserve any remaining Docker
			// padding while keeping the byte cap in force.
			_, err = io.Copy(cw, r)
			return err
		}
		if err != nil {
			return fmt.Errorf("read home archive header: %w", err)
		}
		if err := check(h); err != nil {
			return err
		}
		if h.Size > cw.remaining {
			return fmt.Errorf("%w: member exceeds remaining archive budget", errExportTooLarge)
		}
		before := cw.remaining
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return fmt.Errorf("read home archive member: %w", err)
		}
		// GNU/PAX sparse members may encode holes without putting their
		// bytes on the wire. Charge those holes too, so many individually
		// small sparse members cannot evade the cumulative expanded limit.
		if encoded := before - cw.remaining; h.Size > encoded {
			cw.remaining -= h.Size - encoded
		}
	}
}

// unrestorableError names an entry that a restore could not write back.
type unrestorableError struct {
	entry string // path in the archive, "user/..."
	err   error
}

func (e *unrestorableError) Error() string {
	return fmt.Sprintf("backups cannot hold %q (only files, folders and links with plain names): %v", e.entry, e.err)
}

func (e *unrestorableError) Unwrap() error { return e.err }

// checkRestorable applies to one entry what a restore does to it: the new root
// (rerootEntry), the socket proxy's rules (hometar) and both tar writers.
func checkRestorable(rules *hometar.Checker, h tar.Header) error {
	entry := h.Name
	skip, err := rerootEntry(&h)
	if skip {
		return nil
	}
	if err == nil {
		err = tar.NewWriter(io.Discard).WriteHeader(&h)
	}
	var clean *tar.Header
	if err == nil {
		clean, err = rules.Check(&h)
	}
	if err == nil {
		err = tar.NewWriter(io.Discard).WriteHeader(clean)
	}
	if err != nil {
		return &unrestorableError{entry: entry, err: err}
	}
	return nil
}

type archiveLimitWriter struct {
	w         io.Writer
	remaining int64
}

func (w *archiveLimitWriter) Write(p []byte) (int, error) {
	tooLarge := int64(len(p)) > w.remaining
	if tooLarge {
		p = p[:w.remaining]
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err == nil && tooLarge {
		err = errExportTooLarge
	}
	return n, err
}

// exportLimits bound home exports (Config.ExportTimeout, ExportMaxBytes,
// ExportConcurrency).
type exportLimits struct {
	timeout  time.Duration
	idle     time.Duration
	maxBytes int64
	slots    chan struct{}
	mu       sync.Mutex
	users    map[string]bool
}

// deadlineWriter is a destination whose blocked writes can be cut off. The
// deadline only stops reads from Docker; a client that stops reading would
// otherwise hold the helper lock and an export slot forever (security audit
// run 2).
type deadlineWriter interface {
	SetWriteDeadline(time.Time) error
}

// idleDeadlineWriter moves the destination's write deadline to now+idle
// before every write (never past the absolute deadline), so a client that
// stalls loses the helper lock and export slot after idle rather than only
// at the overall ExportTimeout. A blocked write fails with os.ErrDeadline.
type idleDeadlineWriter struct {
	w      io.Writer
	dw     deadlineWriter
	idle   time.Duration
	max    time.Time
	hasMax bool
}

func (iw *idleDeadlineWriter) Write(p []byte) (int, error) {
	d := time.Now().Add(iw.idle)
	if iw.hasMax && d.After(iw.max) {
		d = iw.max
	}
	_ = iw.dw.SetWriteDeadline(d)
	return iw.w.Write(p)
}

// defaultSnapshotStreamMax caps a snapshot restore or download when no export
// cap is configured (EXPORT_MAX_BYTES and HOME_VOLUME_SIZE both unset). With a
// cap, the stream limit equals ExportMaxBytes, because a stored snapshot
// is an export. Taken uncompressed, it cannot be larger than that cap.
const defaultSnapshotStreamMax int64 = 64 << 30

// snapshotStreamMax is the byte limit for reading a stored snapshot: for the
// download (size of the stored file) and for the restore (size after gunzip).
func (m *manager) snapshotStreamMax() int64 {
	if n := m.exportLimits.maxBytes; n > 0 {
		return n
	}
	return defaultSnapshotStreamMax
}

// errSnapshotTooLarge: a stored snapshot is larger than the stream limit.
var errSnapshotTooLarge = errors.New("the snapshot is larger than the export limit")

// limitedReader returns errSnapshotTooLarge, not EOF, once more than n bytes
// can be read. A silent cut would leave a half-restored home that looks fine.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, errSnapshotTooLarge
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, errSnapshotTooLarge
	}
	return n, err
}

// errExportTooLarge: the home's tar is larger than the export cap, usually
// because of sparse files, which the home quota barely charges.
var errExportTooLarge = errors.New("the home is larger than the export limit")

var errExportBusy = errors.New("a home export for this user is already in progress")

// holdHome takes the locks of every container of the user that uses home, so
// none of them is started or changed meanwhile. It touches no container. The
// returned function releases the locks.
func (m *manager) holdHome(userID, home string) func() {
	var held []*sync.Mutex
	for _, p := range m.policiesForHome(home) { // sorted: no lock-order inversion between callers
		l := m.lockFor(naming.Container(userID, p))
		l.Lock()
		held = append(held, l)
	}
	return func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i].Unlock()
		}
	}
}

// stopHome stops the user's containers that use home. The caller holds their
// locks (holdHome). It returns the policies whose container was running, also
// with an error, so the caller can start them again (restartPolicies).
func (m *manager) stopHome(ctx context.Context, userID, home string) ([]string, error) {
	var stopped []string
	for _, p := range m.policiesForHome(home) {
		name := naming.Container(userID, p)
		m.mu.Lock()
		delete(m.instances, name)
		m.mu.Unlock()
		ct, err := m.docker.Inspect(ctx, name)
		if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return stopped, fmt.Errorf("inspect %s: %w", name, err)
		}
		if err == nil && ct.State.Running {
			stopped = append(stopped, p)
		}
		if err := m.docker.Stop(ctx, name, 10); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return stopped, fmt.Errorf("stop %s: %w", name, err)
		}
	}
	return stopped, nil
}

// lockHomeTracked is holdHome and stopHome in one. On error the locks are
// already released.
func (m *manager) lockHomeTracked(ctx context.Context, userID, home string) (func(), []string, error) {
	unlock := m.holdHome(userID, home)
	stopped, err := m.stopHome(ctx, userID, home)
	if err != nil {
		unlock()
		return nil, stopped, err
	}
	return unlock, stopped, nil
}

// restartPolicies starts the persistent workspaces of the user again after an
// operation stopped them. Best effort: failures are logged, and the result is
// false if any workspace did not start. The caller must not hold the locks.
func (m *manager) restartPolicies(ctx context.Context, userID string, policies []string) bool {
	if len(policies) == 0 {
		return true
	}
	// Recovery must outlive a cancelled request: the refusal is often caused
	// by exactly that cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	ok := true
	for _, p := range policies {
		if _, err := m.ensure(ctx, userID, "", p, m.policies[p]); err != nil {
			log.Printf("start %q/%q after a home operation: %q", userID, p, err)
			ok = false
		}
	}
	return ok
}

// gone reports that the policy's container no longer exists: a workspace that
// the user removed during a restore must not come back.
func (m *manager) gone(ctx context.Context, userID, policy string) bool {
	_, err := m.docker.Inspect(ctx, naming.Container(userID, policy))
	return errors.Is(err, dockerapi.ErrNotFound)
}

// importHome extracts a tar written by exportHome into the user's home,
// creating the home if needed. Files in the home that the tar does not
// contain stay. Workspaces using the home are stopped first. The policies whose
// container was running are returned, also with an error: the caller may start
// them again (restartPolicies), else they start on their next use.
func (m *manager) importHome(ctx context.Context, userID, home string, r io.Reader) ([]string, error) {
	return m.putHome(ctx, userID, home, r, false)
}

// putHome is importHome. With onlyAbsent it refuses with errHomeExists, before
// it stops or writes anything, if the home exists. That check and the import
// are under the same locks, so no workspace creates the home in between. If a
// home that it creates itself cannot be filled, it removes that home again
// (errNewHomeRemoved, else errHomeIncomplete).
func (m *manager) putHome(ctx context.Context, userID, home string, r io.Reader, onlyAbsent bool) ([]string, error) {
	pols := m.policiesForHome(home)
	if len(pols) == 0 {
		return nil, fmt.Errorf("no persistent policy uses home %q", home)
	}
	defer m.holdHome(userID, home)()
	_, err := m.ownedVolume(ctx, userID, home)
	absent := errors.Is(err, errNoHome)
	switch {
	case err != nil && !absent:
		return nil, err
	case onlyAbsent && !absent:
		return nil, errHomeExists
	}
	stopped, err := m.stopHome(ctx, userID, home)
	if err != nil {
		return stopped, err
	}
	if !absent {
		return stopped, m.extractHome(ctx, userID, home, r)
	}
	err = m.docker.CreateVolume(ctx, naming.Volume(userID, home), map[string]string{naming.LabelUser: userID, naming.LabelPolicy: pols[0]})
	if err != nil {
		err = fmt.Errorf("create volume: %w", err) // it may exist all the same
	} else {
		err = m.extractHome(ctx, userID, home, r)
	}
	if err == nil {
		return stopped, nil
	}
	// The home did not exist when the locks were taken, so what is there now
	// comes from this call. The cleanup must outlive a cancelled request.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if rerr := m.removeHomeLocked(cctx, userID, home); rerr != nil {
		return stopped, fmt.Errorf("%w (%v): %w", errHomeIncomplete, rerr, err)
	}
	return stopped, fmt.Errorf("%w: %w", errNewHomeRemoved, err)
}

// extractHome writes the tar r into the existing home. The caller holds the
// locks of the home and has stopped its containers.
func (m *manager) extractHome(ctx context.Context, userID, home string, r io.Reader) error {
	return m.withHelper(ctx, userID, home, func(helper string) error {
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(rerootHomeTar(r, pw)) }()
		defer pr.Close()
		if err := m.docker.PutHomeArchive(ctx, helper, pr); err != nil {
			return fmt.Errorf("%w: %w", errPartialRestore, err)
		}
		return nil
	})
}

// removeHome deletes all of the user's containers that use home and then the
// home volume itself. The socket proxy must allow it (ALLOW_HOME_REMOVE=1).
func (m *manager) removeHome(ctx context.Context, userID, home string) error {
	if _, err := m.ownedVolume(ctx, userID, home); errors.Is(err, errNoHome) {
		return nil
	} else if err != nil {
		return err
	}
	unlock, _, err := m.lockHomeTracked(ctx, userID, home)
	if err != nil {
		return err
	}
	defer unlock()
	return m.removeHomeLocked(ctx, userID, home)
}

// removeHomeLocked is removeHome for a caller that holds the locks of the home
// and has stopped its containers (lockHomeTracked).
func (m *manager) removeHomeLocked(ctx context.Context, userID, home string) error {
	volume, err := m.ownedVolume(ctx, userID, home)
	if errors.Is(err, errNoHome) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, p := range m.policiesForHome(home) {
		if err := m.docker.Remove(ctx, naming.Container(userID, p)); err != nil {
			return err
		}
	}
	// Wait for a running export of this home (same lock order as importHome:
	// container locks, then the helper's).
	helper := naming.Archive(userID, home)
	release, err := m.lockHelper(ctx, helper)
	if err != nil {
		return err
	}
	defer release()
	if err := m.docker.Remove(ctx, helper); err != nil {
		return err
	}
	return m.docker.RemoveVolume(ctx, volume)
}

// rerootHomeTar turns Docker's "user/..." entries into entries relative to
// the home directory itself (what PUT ...?path=/home/user expects) and drops
// the entry for the directory itself. Anything outside "user/" is refused, and
// so is an archive without its end marker.
func rerootHomeTar(in io.Reader, out io.Writer) error {
	tr := tar.NewReader(hometar.NeedMore(in))
	tw := tar.NewWriter(out)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return fmt.Errorf("archive: %w", err)
		}
		skip, err := rerootEntry(h)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

// rerootEntry changes the names in h for rerootHomeTar. skip marks the entry
// of the home directory itself.
func rerootEntry(h *tar.Header) (skip bool, err error) {
	strip := func(name string) (string, bool) {
		rest, ok := strings.CutPrefix(strings.TrimPrefix(name, "./"), "user/")
		rest = strings.TrimSuffix(rest, "/")
		clean := path.Clean(rest) == rest && rest != ".." && !strings.HasPrefix(rest, "../") && !strings.HasPrefix(rest, "/")
		return rest, ok && rest != "" && clean
	}
	if n := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/"); n == "user" {
		return true, nil
	}
	name, ok := strip(h.Name)
	if !ok {
		return false, fmt.Errorf("archive entry %q is not below user/", h.Name)
	}
	h.Name = name
	if h.Typeflag == tar.TypeLink {
		if h.Linkname, ok = strip(h.Linkname); !ok {
			return false, fmt.Errorf("archive hard link %q points outside user/", name)
		}
	}
	return false, nil
}

// lockHelper takes the per-home helper lock, giving up when ctx ends: an
// export is paced by its reader (a download), so whoever waits behind it
// (archiving a departed user, deleting the home) must not wait forever
// (security audit run 1).
func (m *manager) lockHelper(ctx context.Context, helper string) (func(), error) {
	m.mu.Lock()
	if m.helperSem == nil {
		m.helperSem = map[string]chan struct{}{}
	}
	sem, ok := m.helperSem[helper]
	if !ok {
		sem = make(chan struct{}, 1)
		m.helperSem[helper] = sem
	}
	m.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("home is busy (an export is running): %w", ctx.Err())
	}
}
