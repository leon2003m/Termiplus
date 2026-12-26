package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
)

// Policy describes one kind of terminal environment. Users reach a policy via
// the URL prefix /p/<name>; Open WebUI group access decides who sees which.
type Policy struct {
	// Label is the name shown to people (e.g. "Temporary terminal"). Optional;
	// the policy name is shown without it.
	Label string `json:"label,omitempty"`
	// Description is a short help text shown under the label. Optional.
	Description string `json:"description,omitempty"`

	Runtime  string  `json:"runtime"`
	MemoryMB int64   `json:"memory_mb"`
	CPUs     float64 `json:"cpus"`
	Pids     int64   `json:"pids"`
	// Home groups policies that share one home volume per user. Defaults to
	// the policy name. Give terminal and desktop the same value to share files.
	// Ignored for ephemeral policies.
	Home string `json:"home,omitempty"`
	// Storage is "persistent" (default): one container per user with a home
	// volume that survives restarts. "ephemeral": a fresh container per chat
	// with no volume, deleted when idle.
	Storage string `json:"storage,omitempty"`
	// IdleTimeout overrides the global idle timeout, e.g. "10m".
	IdleTimeout string `json:"idle_timeout,omitempty"`
	// MaxPerUser caps concurrent ephemeral sandboxes per user (default 3).
	// When reached, the user's least recently used idle sandbox is deleted.
	MaxPerUser int `json:"max_per_user,omitempty"`
	// Desktop enables Open Terminal's native desktop and browser for the
	// policy. The selected image must supply the graphical dependencies.
	Desktop bool `json:"desktop,omitempty"`
	// DesktopSize is the desktop's screen in pixels, e.g. "1920x1080"; without
	// it 1280x800. Needs Desktop.
	DesktopSize string `json:"desktop_size,omitempty"`
	// DesktopSizeChoice lets users choose the desktop size in the console;
	// DesktopSize is then the default. Only for an image that supports
	// desktop_size. Needs a persistent Desktop.
	DesktopSizeChoice bool `json:"desktop_size_choice,omitempty"`
	// Image runs this policy on another image than TERMINAL_IMAGE (e.g. a
	// data-science or Node image). The socket proxy must list it in
	// EXTRA_IMAGES. It must be built on the termiplus terminal image (Open
	// Terminal on the same port, the same start script).
	Image string `json:"image,omitempty"`
	// Egress is "internet" (default): the sandbox network, public internet
	// allowed, internal ranges denied by deploy/firewall.sh. "offline": the
	// workspace joins OFFLINE_NETWORK, a Docker internal network with no route
	// out and no DNS; only the gateway reaches it. The gateway refuses to start
	// with an offline policy when OFFLINE_NETWORK is not configured.
	Egress string `json:"egress,omitempty"`
	// Locale sets LANG in the workspace, e.g. "de_DE.UTF-8" (default C.UTF-8).
	Locale string `json:"locale,omitempty"`
	// Keyboard is the desktop's XKB layout, e.g. "de". Needs Desktop.
	Keyboard string `json:"keyboard,omitempty"`
	// Record records the desktop screen to ~/recordings (2 fps, kept two
	// days) so the user can review what a model did. Needs Desktop.
	Record bool `json:"record,omitempty"`

	idle time.Duration
}

var (
	localeRe   = regexp.MustCompile(`^(C|[a-z]{2,3}(_[A-Z]{2})?)\.UTF-8$`)
	keyboardRe = regexp.MustCompile(`^[a-z]{2,8}$`)
)

func (p Policy) ephemeral() bool { return p.Storage == storageEphemeral }

func (p Policy) offline() bool { return p.Egress == egressOffline }

const (
	storagePersistent = "persistent"
	storageEphemeral  = "ephemeral"

	egressInternet = "internet"
	egressOffline  = "offline"
)

// activity is the use of one running container. Every instance that describes
// the same running container shares it, so a request that began before a
// refresh of the cached instance still counts, and ends, in the right place.
// A container that was started or created again gets a new one. Guarded by
// manager.mu.
type activity struct {
	lastUsed time.Time
	requests int // requests in progress (see acquire)
	conns    int // open WebSocket sessions (terminal and desktop stream)
}

// busy reports whether the container is in use and must be neither stopped as
// idle nor evicted.
func (a *activity) busy() bool { return a.requests > 0 || a.conns > 0 }

type instance struct {
	*activity
	previewMu   sync.Mutex
	previewData []byte
	previewAt   time.Time
	name        string
	userHash    string
	userID      string // owner, from the request that created it or its label
	ephemeral   bool
	idle        time.Duration
	addr        string // host:port reachable from the gateway
	key         string // per-container Open Terminal API key
	ready       bool
	startedAt   time.Time
	desktop     bool
	desktopSize string // of the policy the container was checked against
	// controlSession is the session id of an ephemeral sandbox created through
	// the control API, so it can be listed with a usable handle. In memory only
	// (ephemerals are throwaway); never set for Open WebUI chat sandboxes.
	controlSession string
}

type manager struct {
	docker       *dockerapi.Client
	image        string
	network      string
	port         int
	keySecret    []byte
	startWait    time.Duration
	idle         time.Duration
	maxRunning   int
	policies     map[string]Policy
	addrFor      func(name string, port int) string // overridable in tests
	forwarderDNS string                             // resolver to pin terminals to, or ""
	// offlineNetwork is the Docker internal network for "egress": "offline"
	// policies, or "" when none is configured (then no policy may be offline).
	offlineNetwork string

	stats counters

	mu        sync.Mutex
	instances map[string]*instance
	locks     map[string]*sync.Mutex

	// admitMu makes "count, then reserve" atomic for container starts, so
	// concurrent requests cannot all pass the MaxRunning and MaxPerUser checks
	// against the same snapshot. pending holds the names being started.
	admitMu sync.Mutex
	pending map[string]bool

	helperSem map[string]chan struct{} // per-home archive helper locks (homes.go)

	sizes *desktopSizeStore // users' desktop sizes; nil without BackupDir

	exportLimits exportLimits
}

func (m *manager) lockFor(name string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lockForLocked(name)
}

// lockForLocked is lockFor for a caller that holds m.mu.
func (m *manager) lockForLocked(name string) *sync.Mutex {
	l, ok := m.locks[name]
	if !ok {
		l = &sync.Mutex{}
		m.locks[name] = l
	}
	return l
}

// containerKey derives the per-container API key. Nothing to store, and
// rotating KEY_SECRET changes the config hash so containers get recreated.
func (m *manager) containerKey(name string) string {
	mac := hmac.New(sha256.New, m.keySecret)
	mac.Write([]byte(name))
	return hex.EncodeToString(mac.Sum(nil))
}

// networkFor returns the Docker network a policy's containers join.
func (m *manager) networkFor(pol Policy) string {
	if pol.offline() {
		return m.offlineNetwork
	}
	return m.network
}

// networkOK reports whether a container is attached to exactly the network
// its policy asks for and nothing else. NetworkMode alone is not enough: a
// network added later with `docker network connect` (by a host admin, or a
// future bug) shows up only in NetworkSettings.Networks, and would give an
// offline workspace a route out.
func (m *manager) networkOK(ct *dockerapi.Container, pol Policy) bool {
	want := m.networkFor(pol)
	if ct.HostConfig.NetworkMode != want {
		return false
	}
	nets := ct.NetworkSettings.Networks
	if len(nets) != 1 {
		return false
	}
	_, ok := nets[want]
	return ok
}

// imageFor returns the image a policy's containers run.
func (m *manager) imageFor(pol Policy) string {
	if pol.Image != "" {
		return pol.Image
	}
	return m.image
}

func (m *manager) configHash(pol Policy, policyName string) string {
	secretFP := sha256.Sum256(m.keySecret)
	// Display texts do not affect the container: changing them must not
	// recreate anyone's workspace.
	pol.Label, pol.Description = "", ""
	// Nor does allowing a choice: a user's size is hashed as DesktopSize.
	pol.DesktopSizeChoice = false
	// Policies without their own image hash exactly as before, so existing
	// containers are not recreated by this field's introduction.
	b, _ := json.Marshal([]any{m.imageFor(pol), m.networkFor(pol), m.port, pol, policyName, hex.EncodeToString(secretFP[:4]), m.forwarderDNS})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// startHeadroom is added to startWait to bound a detached start: it covers
// the Docker calls (inspect, create, start) around the readiness wait.
const startHeadroom = 60 * time.Second

// ensure returns a ready instance for (user, policy) or, for ephemeral
// policies, for (user, session, policy), creating or starting it when needed.
//
// The work runs detached from ctx: when the client goes away (for example a
// timeout in the caller) the caller returns at once, but the start continues
// up to startWait+startHeadroom, so the next request finds the workspace
// ready. The per-name lock makes a second request wait for the same start.
// Callers reach this only after authentication.
func (m *manager) ensure(ctx context.Context, userID, sessionID, policyName string, pol Policy) (*instance, error) {
	return m.detached(ctx, func(dctx context.Context) (*instance, error) {
		return m.doEnsure(dctx, userID, sessionID, policyName, pol)
	})
}

// acquire is ensure for a request that uses the workspace: until release is
// called, the workspace is neither stopped as idle nor evicted.
func (m *manager) acquire(ctx context.Context, userID, sessionID, policyName string, pol Policy) (*instance, func(), error) {
	var gone string
	for range 5 {
		inst, err := m.ensure(ctx, userID, sessionID, policyName, pol)
		if err != nil {
			return nil, nil, err
		}
		if m.reserve(inst) {
			return inst, func() { m.unreserve(inst) }, nil
		}
		// Stopped or evicted right after ensure returned: start it again.
		gone = inst.name
	}
	return nil, nil, fmt.Errorf("container %s was stopped again after each start", gone)
}

// reserve counts one more request on the container of inst, unless the
// gateway has given that container up since. Whoever stops or removes an idle
// container takes it out of m.instances first, under the same mutex.
func (m *manager) reserve(inst *instance) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.instances[inst.name]; cur == nil || cur.activity != inst.activity {
		return false
	}
	inst.requests++
	inst.lastUsed = time.Now()
	return true
}

func (m *manager) unreserve(inst *instance) {
	m.mu.Lock()
	inst.requests--
	inst.lastUsed = time.Now()
	m.mu.Unlock()
}

// detached runs a start with the context and timeout described at ensure.
func (m *manager) detached(ctx context.Context, start func(context.Context) (*instance, error)) (*instance, error) {
	type result struct {
		inst *instance
		err  error
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.startWait+startHeadroom)
	ch := make(chan result, 1)
	go func() {
		defer cancel()
		inst, err := start(dctx)
		ch <- result{inst, err}
	}()
	select {
	case r := <-ch:
		return r.inst, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *manager) doEnsure(ctx context.Context, userID, sessionID, policyName string, pol Policy) (*instance, error) {
	name := naming.Container(userID, policyName)
	if pol.ephemeral() {
		name = naming.Ephemeral(userID, sessionID, policyName)
	}
	l := m.lockFor(name)
	l.Lock()
	defer l.Unlock()
	return m.ensureLocked(ctx, name, userID, sessionID, policyName, pol)
}

// ensureLocked is doEnsure for a caller that holds the lock of name.
func (m *manager) ensureLocked(ctx context.Context, name, userID, sessionID, policyName string, pol Policy) (*instance, error) {
	// Read the user's choice under the lock (see setDesktopSize).
	pol = m.userPolicy(userID, policyName, pol)

	m.mu.Lock()
	inst := m.instances[name]
	if inst != nil && inst.userID != userID {
		// Same container name, different owner: a 64-bit hash collision or
		// a corrupted cache. Refuse without touching the cached instance, so
		// the other user's workspace is neither routed to nor disturbed.
		m.mu.Unlock()
		return nil, fmt.Errorf("container %s belongs to another user", name)
	}
	if inst != nil && inst.ready {
		fresh := time.Since(inst.lastUsed) < probeAfter
		m.mu.Unlock()
		// A container unused for a while may have been stopped or removed
		// outside the gateway; check it is still there before routing to it.
		if fresh || m.probe(ctx, inst) {
			m.touch(inst, 0)
			return inst, nil
		}
		log.Printf("%q no longer answers, re-checking container", name)
		m.invalidate(name)
	} else {
		m.mu.Unlock()
	}

	want := m.configHash(pol, policyName)
	ct, err := m.docker.Inspect(ctx, name)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		ct = nil
	case err != nil:
		return nil, err
	}

	if ct != nil {
		if ct.Config.Labels[naming.LabelUser] != userID {
			// 64-bit hash collision or tampering: refuse rather than mix users.
			return nil, fmt.Errorf("container %s belongs to another user", name)
		}
		if ct.Config.Labels[naming.LabelConfig] != want || (pol.ephemeral() && !ct.State.Running) ||
			!m.networkOK(ct, pol) {
			// The networks are checked against the container itself, not only
			// its config label, so a workspace is never reused on a network with
			// more egress than its policy allows.
			log.Printf("recreating %q: config or network changed, or stopped sandbox", name)
			if err := m.docker.Remove(ctx, name); err != nil {
				return nil, err
			}
			ct = nil
		} else if !pol.ephemeral() && !ct.State.Running && m.imageOutdated(ctx, ct, m.imageFor(pol)) {
			// Same config but the image tag now points to a newer image. Only a
			// stopped workspace is recreated; its home volume is kept.
			log.Printf("recreating %q: stopped and image updated", name)
			m.stats.imageRecreates.Add(1)
			if err := m.docker.Remove(ctx, name); err != nil {
				return nil, err
			}
			ct = nil
		}
	}

	if ct == nil || !ct.State.Running {
		// The container of the cached instance is gone: what still counts on it
		// must not count for the new one.
		m.mu.Lock()
		delete(m.instances, name)
		m.mu.Unlock()
		release, err := m.admit(ctx, name, pol)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	if ct == nil {
		if err := m.create(ctx, name, userID, policyName, pol, want); err != nil {
			return nil, err
		}
	}
	if ct == nil || !ct.State.Running {
		if err := m.docker.Start(ctx, name); err != nil {
			return nil, err
		}
		log.Printf("started %q (policy %q)", name, policyName)
		m.stats.starts.Add(1)
	}

	inst = &instance{
		name:      name,
		userHash:  naming.UserHash(name),
		userID:    userID,
		ephemeral: pol.ephemeral(),
		idle:      m.idleFor(pol),
		addr:      m.addrFor(name, m.port),
		key:       m.containerKey(name),
		desktop:   pol.Desktop,

		desktopSize: pol.DesktopSize,
	}
	if pol.ephemeral() && strings.HasPrefix(sessionID, controlSessionPrefix) {
		inst.controlSession = sessionID
	}
	if err := m.waitReady(ctx, inst); err != nil {
		return nil, err
	}
	inst.ready = true
	now := time.Now()
	if ct == nil || !ct.State.Running {
		inst.startedAt = now
	} else {
		// Adopted after a gateway restart: Docker knows when it started.
		inst.startedAt = dockerStarted(ct)
	}

	m.mu.Lock()
	if old := m.instances[name]; old != nil {
		inst.activity = old.activity // the same running container
	} else {
		inst.activity = &activity{}
	}
	inst.lastUsed = now
	m.instances[name] = inst
	m.mu.Unlock()
	return inst, nil
}

// imageOutdated reports whether ct was created from another image than the
// one ref points to now. When that cannot be determined (an older socket
// proxy denies the lookup, the image is missing), the container is kept.
func (m *manager) imageOutdated(ctx context.Context, ct *dockerapi.Container, ref string) bool {
	if ct.Image == "" {
		return false
	}
	id, err := m.docker.ImageID(ctx, ref)
	if err != nil {
		log.Printf("image check for %q skipped: %q", strings.TrimPrefix(ct.Name, "/"), err)
		return false
	}
	return id != ct.Image
}

// admit checks the capacity limits for starting name and reserves its slot
// until the returned release is called (when ensure returns). Starts that
// are still in progress count as running, so concurrent requests see each
// other.
func (m *manager) admit(ctx context.Context, name string, pol Policy) (func(), error) {
	m.admitMu.Lock()
	defer m.admitMu.Unlock()
	list, err := m.docker.List(ctx)
	if err != nil {
		return nil, err
	}
	victims, err := m.planRoom(list, name, pol)
	if err != nil {
		return nil, err
	}
	defer unlockAll(victims)
	if err := m.evict(ctx, victims); err != nil {
		return nil, err
	}
	if m.pending == nil {
		m.pending = map[string]bool{}
	}
	m.pending[name] = true
	return func() {
		m.admitMu.Lock()
		delete(m.pending, name)
		m.admitMu.Unlock()
	}, nil
}

// checkCapacity counts running containers plus starts in progress (pending,
// not yet running), without the victims that are about to be removed. A
// victim that does not run frees no slot. Call with admitMu held.
func (m *manager) checkCapacity(list []dockerapi.ListItem, self string, victims []victim) error {
	if m.maxRunning <= 0 {
		return nil
	}
	leaving := map[string]bool{}
	for _, v := range victims {
		leaving[v.name] = true
	}
	running := 0
	isRunning := map[string]bool{}
	for _, c := range list {
		if c.State != "running" {
			continue
		}
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
			isRunning[name] = true
		}
		if !leaving[name] {
			running++
		}
	}
	for n := range m.pending {
		if n != self && !isRunning[n] {
			running++
		}
	}
	if running >= m.maxRunning {
		return errCapacity
	}
	return nil
}

var (
	errCapacity  = errors.New("too many running terminals, try again later")
	errUserLimit = errors.New("too many temporary sandboxes in use, close one first")
)

func (m *manager) idleFor(pol Policy) time.Duration {
	if pol.idle > 0 {
		return pol.idle
	}
	return m.idle
}

// victim is a sandbox that admit deletes to make room. Its name lock is held.
type victim struct {
	name   string
	inst   *instance // nil when this gateway does not know it
	unlock func()
}

// planRoom chooses what to delete so that name can start, and refuses when
// that is not enough. A refusal changes nothing. The chosen sandboxes are the
// user's least recently used ones without a request or open session; one whose
// lock is held is in use too. On success they are locked and no longer
// routable, and the caller removes them. Call with admitMu held.
func (m *manager) planRoom(list []dockerapi.ListItem, name string, pol Policy) ([]victim, error) {
	// Under m.mu no request can reserve a sandbox between the choice and the
	// decision. TryLock never waits, so holding m.mu and admitMu is safe.
	m.mu.Lock()
	defer m.mu.Unlock()
	var victims []victim
	var err error
	if pol.ephemeral() {
		victims, err = m.pickVictims(list, name, pol)
	}
	if err == nil {
		err = m.checkCapacity(list, name, victims)
	}
	if err != nil {
		unlockAll(victims)
		return nil, err
	}
	for _, v := range victims {
		delete(m.instances, v.name)
	}
	return victims, nil
}

func unlockAll(victims []victim) {
	for _, v := range victims {
		v.unlock()
	}
}

// pickVictims enforces the per-user cap on ephemeral sandboxes: it locks and
// returns those that must go before self can start. Call with admitMu and
// m.mu held. The caller unlocks them, also with an error.
func (m *manager) pickVictims(list []dockerapi.ListItem, self string, pol Policy) ([]victim, error) {
	max := pol.MaxPerUser
	if max <= 0 {
		max = 3
	}
	userHash := naming.UserHash(self)
	mine := func(n string) bool {
		return n != self && naming.EphemeralName.MatchString(n) && naming.UserHash(n) == userHash
	}
	excess := 1 - max // self needs one place
	// Sandboxes of this user still being started count too; they are never
	// evicted (they are in use by the request starting them).
	for n := range m.pending {
		if mine(n) {
			excess++
		}
	}
	var idle []victim
	for _, c := range list {
		if len(c.Names) == 0 {
			continue
		}
		n := strings.TrimPrefix(c.Names[0], "/")
		if !mine(n) || m.pending[n] {
			continue
		}
		excess++
		if inst := m.instances[n]; inst == nil || !inst.busy() {
			idle = append(idle, victim{name: n, inst: inst})
		}
	}
	lastUsed := func(v victim) time.Time {
		if v.inst == nil {
			return time.Time{} // unknown to this gateway: treat as oldest
		}
		return v.inst.lastUsed
	}
	sort.SliceStable(idle, func(i, j int) bool { return lastUsed(idle[i]).Before(lastUsed(idle[j])) })
	var victims []victim
	for _, v := range idle {
		if len(victims) >= excess {
			break
		}
		if l := m.lockForLocked(v.name); l.TryLock() {
			v.unlock = l.Unlock
			victims = append(victims, v)
		}
	}
	if len(victims) < excess {
		return victims, errUserLimit
	}
	return victims, nil
}

// evict removes the planned victims. When Docker does not confirm a removal,
// that sandbox and the remaining ones may still exist, so they are registered
// again and the start fails.
func (m *manager) evict(ctx context.Context, victims []victim) error {
	for i, v := range victims {
		if err := m.docker.Remove(ctx, v.name); err != nil {
			m.mu.Lock()
			for _, kept := range victims[i:] {
				if kept.inst != nil {
					kept.inst.ready = false // check the container before the next use
					m.instances[kept.name] = kept.inst
				}
			}
			m.mu.Unlock()
			return fmt.Errorf("make room for a new sandbox: %w", err)
		}
		log.Printf("deleted %q to make room for a new sandbox", v.name)
		m.stats.sandboxesDeleted.Add(1)
	}
	return nil
}

func (m *manager) create(ctx context.Context, name, userID, policyName string, pol Policy, cfg string) error {
	labels := map[string]string{naming.LabelUser: userID, naming.LabelPolicy: policyName}
	mounts := []map[string]any{}
	volume := "" // the home; none for an ephemeral sandbox
	if pol.ephemeral() {
		labels[naming.LabelStorage] = storageEphemeral
	} else {
		home := pol.Home
		if home == "" {
			home = policyName
		}
		volume = naming.Volume(userID, home)
		// Defense in depth, mirroring the container ownership check above: if a
		// volume of this name already exists, confirm it belongs to this user
		// before reusing it. Guards against a 64-bit user-hash collision handing
		// one user another's persistent home.
		if existing, err := m.docker.InspectVolume(ctx, volume); err == nil {
			if existing.Labels[naming.LabelUser] != userID {
				return fmt.Errorf("volume %s belongs to another user", volume)
			}
		} else if !errors.Is(err, dockerapi.ErrNotFound) {
			return fmt.Errorf("inspect volume: %w", err)
		}
		if err := m.docker.CreateVolume(ctx, volume, labels); err != nil {
			return fmt.Errorf("create volume: %w", err)
		}
		labels[naming.LabelStorage] = storagePersistent
		mounts = append(mounts, map[string]any{"Type": "volume", "Source": volume, "Target": naming.HomeDir})
	}
	labels[naming.LabelConfig] = cfg
	hostConfig := map[string]any{
		"Runtime":     pol.Runtime,
		"NetworkMode": m.networkFor(pol),
		"Memory":      pol.MemoryMB << 20,
		"NanoCpus":    int64(pol.CPUs * 1e9),
		"PidsLimit":   pol.Pids,
		"Mounts":      mounts,
	}
	// Pin the terminal to the internal forwarder when one is configured. The
	// socket proxy independently accepts only this one address, so a tampered
	// gateway cannot point a terminal at any other resolver.
	env := []string{"OPEN_TERMINAL_API_KEY=" + m.containerKey(name)}
	// Offline workspaces get no resolver: the forwarder is not on their network.
	if m.forwarderDNS != "" && !pol.offline() {
		hostConfig["Dns"] = []string{m.forwarderDNS}
		// Docker still writes its embedded resolver into resolv.conf, which
		// gVisor cannot reach (#3); the image's start script uses this instead.
		env = append(env, "OPEN_TERMINAL_RESOLVER="+m.forwarderDNS)
	}
	env = append(env, fmt.Sprintf("OPEN_TERMINAL_ENABLE_DESKTOP=%t", pol.Desktop), fmt.Sprintf("OPEN_TERMINAL_ENABLE_BROWSER=%t", pol.Desktop))
	if pol.Desktop {
		env = append(env, "OPEN_TERMINAL_DESKTOP_SIZE="+pol.DesktopSize)
		if pol.Keyboard != "" {
			env = append(env, "OPEN_TERMINAL_KEYBOARD="+pol.Keyboard)
		}
		if pol.Record {
			env = append(env, "OPEN_TERMINAL_RECORD=1")
		}
	}
	if pol.Locale != "" {
		env = append(env, "OPEN_TERMINAL_LOCALE="+pol.Locale)
	}
	spec := map[string]any{
		"Image":      m.imageFor(pol),
		"Env":        env,
		"Labels":     labels,
		"HostConfig": hostConfig,
	}
	if err := m.docker.Create(ctx, name, spec); err != nil {
		return m.createError(ctx, pol, volume, err)
	}
	log.Printf("created %q (policy %q, runtime %q, storage %q)", name, policyName, pol.Runtime, labels[naming.LabelStorage])
	return nil
}

// probeAfter is how long an instance may be idle before the next request
// first checks that its container still answers.
const probeAfter = 10 * time.Second

func (m *manager) probe(ctx context.Context, inst *instance) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+inst.addr+"/health", nil)
	resp, err := healthClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (m *manager) waitReady(ctx context.Context, inst *instance) error {
	ctx, cancel := context.WithTimeout(ctx, m.startWait)
	defer cancel()
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+inst.addr+"/health", nil)
		resp, err := healthClient.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not become ready: %w", inst.name, ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (m *manager) invalidate(name string) {
	m.mu.Lock()
	if inst := m.instances[name]; inst != nil {
		inst.ready = false
	}
	m.mu.Unlock()
}

func (m *manager) touch(inst *instance, connDelta int) {
	m.mu.Lock()
	inst.lastUsed = time.Now()
	inst.conns += connDelta
	m.mu.Unlock()
}

// adopt registers already running managed containers after a gateway restart
// so the reaper can stop them once idle, and removes those on the wrong
// networks. See checkNetworks.
func (m *manager) adopt(ctx context.Context) { m.checkNetworks(ctx) }

// checkNetworks lists the running managed containers from Docker, removes any
// that is attached to a network its policy does not allow (its home volume
// stays: it may have a route out that its policy forbids, and an adopted
// instance is reused without another check), and registers the others that
// the gateway does not know yet, so the reaper sees them. It runs at startup
// and every minute. Listing from Docker rather than from m.instances means a
// container whose removal or inspection failed is retried on the next pass.
func (m *manager) checkNetworks(ctx context.Context) {
	list, err := m.docker.List(ctx)
	if err != nil {
		log.Printf("network check: %q", err)
		return
	}
	for _, c := range list {
		if c.State != "running" || len(c.Names) == 0 {
			continue
		}
		name := strings.TrimPrefix(c.Names[0], "/")
		if !naming.IsManagedContainer(name) {
			continue
		}
		m.checkNetwork(ctx, name)
	}
}

func (m *manager) checkNetwork(ctx context.Context, name string) {
	l := m.lockFor(name)
	l.Lock()
	defer l.Unlock()
	ct, err := m.docker.Inspect(ctx, name)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return
	case err != nil:
		log.Printf("network check %q: %q", name, err)
		return
	case !ct.State.Running:
		return
	}
	pol := m.policies[ct.Config.Labels[naming.LabelPolicy]]
	if !m.networkOK(ct, pol) {
		m.mu.Lock()
		delete(m.instances, name)
		m.mu.Unlock()
		log.Printf("removing %q: attached to networks its policy does not allow", name)
		if err := m.docker.Remove(ctx, name); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			log.Printf("remove %q: %q", name, err)
		}
		return
	}
	m.mu.Lock()
	if _, ok := m.instances[name]; !ok {
		m.instances[name] = &instance{
			name:      name,
			userHash:  naming.UserHash(name),
			userID:    ct.Config.Labels[naming.LabelUser],
			ephemeral: naming.EphemeralName.MatchString(name),
			idle:      m.idleFor(pol),
			activity:  &activity{lastUsed: time.Now()},
			startedAt: dockerStarted(ct),
			desktop:   pol.Desktop,
		}
	}
	m.mu.Unlock()
}

// dockerStarted is the container's start time as Docker reports it, or the
// zero time when Docker gives none.
func dockerStarted(ct *dockerapi.Container) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, ct.State.StartedAt)
	return t
}

// reap stops persistent containers and deletes ephemeral ones once they have
// been idle longer than their idle timeout. Persistent volumes stay, so the
// next request simply starts the container again.
func (m *manager) reap(ctx context.Context) {
	now := time.Now()
	var victims []string
	m.mu.Lock()
	for name, inst := range m.instances {
		if !inst.busy() && now.Sub(inst.lastUsed) > inst.idle {
			victims = append(victims, name)
		}
	}
	m.mu.Unlock()
	for _, name := range victims {
		l := m.lockFor(name)
		l.Lock()
		m.mu.Lock()
		inst := m.instances[name]
		still := inst != nil && !inst.busy() && time.Since(inst.lastUsed) > inst.idle
		if still {
			delete(m.instances, name)
		}
		m.mu.Unlock()
		switch {
		case still && inst.ephemeral:
			if err := m.docker.Remove(ctx, name); err != nil {
				log.Printf("remove %q: %q", name, err)
			} else {
				log.Printf("deleted idle sandbox %q", name)
				m.stats.sandboxesDeleted.Add(1)
			}
		case still:
			if err := m.docker.Stop(ctx, name, 10); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				log.Printf("stop %q: %q", name, err)
			} else {
				log.Printf("stopped idle %q", name)
				m.stats.idleStops.Add(1)
			}
		}
		l.Unlock()
	}
}

func (m *manager) runReaper(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.checkNetworks(ctx)
			m.reap(ctx)
		}
	}
}
