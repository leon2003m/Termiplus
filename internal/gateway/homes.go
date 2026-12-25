package gateway

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"termiplus/internal/dockerapi"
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
		return copyHomeArchive(dst, rc, lim.maxBytes)
	})
}

// copyHomeArchive keeps Docker's tar byte-for-byte, but rejects an oversized
// member at its header, before Docker streams a sparse file's expanded holes.
// The writer also counts headers, padding and trailing bytes against the cap.
// No Docker exec endpoint or running privileged backup helper is needed.
func copyHomeArchive(w io.Writer, r io.Reader, maxBytes int64) error {
	if maxBytes <= 0 {
		_, err := io.Copy(w, r)
		return err
	}
	cw := &archiveLimitWriter{w: w, remaining: maxBytes}
	tr := tar.NewReader(io.TeeReader(r, cw))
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

// lockHome takes the locks of every container of the user that uses home, so
// none of them is started while the home is rewritten, and stops the running
// ones. The returned function releases the locks.
func (m *manager) lockHome(ctx context.Context, userID, home string) (func(), error) {
	unlock, _, err := m.lockHomeTracked(ctx, userID, home)
	return unlock, err
}

// lockHomeTracked is lockHome that also reports the policies whose container
// it stopped because it was running, so a caller that then refuses its
// operation can start them again (restartPolicies). On error the locks are
// already released, and the policies stopped so far are still returned.
func (m *manager) lockHomeTracked(ctx context.Context, userID, home string) (func(), []string, error) {
	pols := m.policiesForHome(home)
	var held []func()
	var stopped []string
	unlock := func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i]()
		}
	}
	for _, p := range pols { // sorted: no lock-order inversion between callers
		name := naming.Container(userID, p)
		l := m.lockFor(name)
		l.Lock()
		held = append(held, l.Unlock)
		m.mu.Lock()
		delete(m.instances, name)
		m.mu.Unlock()
		ct, err := m.docker.Inspect(ctx, name)
		if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			unlock()
			return nil, stopped, fmt.Errorf("inspect %s: %w", name, err)
		}
		if err == nil && ct.State.Running {
			stopped = append(stopped, p)
		}
		if err := m.docker.Stop(ctx, name, 10); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			unlock()
			return nil, stopped, fmt.Errorf("stop %s: %w", name, err)
		}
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
	if len(m.policiesForHome(home)) == 0 {
		return nil, fmt.Errorf("no persistent policy uses home %q", home)
	}
	volume := naming.Volume(userID, home)
	if _, err := m.ownedVolume(ctx, userID, home); errors.Is(err, errNoHome) {
		if err := m.docker.CreateVolume(ctx, volume, map[string]string{naming.LabelUser: userID, naming.LabelPolicy: m.policiesForHome(home)[0]}); err != nil {
			return nil, fmt.Errorf("create volume: %w", err)
		}
	} else if err != nil {
		return nil, err
	}
	unlock, stopped, err := m.lockHomeTracked(ctx, userID, home)
	if err != nil {
		return stopped, err
	}
	defer unlock()
	return stopped, m.withHelper(ctx, userID, home, func(helper string) error {
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(rerootHomeTar(r, pw)) }()
		defer pr.Close()
		return m.docker.PutHomeArchive(ctx, helper, pr)
	})
}

// removeHome deletes all of the user's containers that use home and then the
// home volume itself. The socket proxy must allow it (ALLOW_HOME_REMOVE=1).
func (m *manager) removeHome(ctx context.Context, userID, home string) error {
	volume, err := m.ownedVolume(ctx, userID, home)
	if errors.Is(err, errNoHome) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock, err := m.lockHome(ctx, userID, home)
	if err != nil {
		return err
	}
	defer unlock()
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
// the entry for the directory itself. Anything outside "user/" is refused.
func rerootHomeTar(in io.Reader, out io.Writer) error {
	tr := tar.NewReader(in)
	tw := tar.NewWriter(out)
	strip := func(name string) (string, bool) {
		rest, ok := strings.CutPrefix(strings.TrimPrefix(name, "./"), "user/")
		rest = strings.TrimSuffix(rest, "/")
		clean := path.Clean(rest) == rest && rest != ".." && !strings.HasPrefix(rest, "../") && !strings.HasPrefix(rest, "/")
		return rest, ok && rest != "" && clean
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return fmt.Errorf("archive: %w", err)
		}
		if n := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/"); n == "user" {
			continue
		}
		name, ok := strip(h.Name)
		if !ok {
			return fmt.Errorf("archive entry %q is not below user/", h.Name)
		}
		h.Name = name
		if h.Typeflag == tar.TypeLink {
			if h.Linkname, ok = strip(h.Linkname); !ok {
				return fmt.Errorf("archive hard link %q points outside user/", name)
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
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
