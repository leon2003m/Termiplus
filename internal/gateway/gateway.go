// Package gateway sits between Open WebUI and per-user Open Terminal
// containers. Open WebUI is configured with one admin "Open Terminal"
// connection (auth type Bearer) pointing here; every request it sends carries
// X-User-Id, which the gateway uses to route to that user's own container.
package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"termiplus/internal/denylog"
	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
	"termiplus/internal/netpolicy"
)

type Config struct {
	APIKey      string // what Open WebUI sends as Bearer / WebSocket auth token
	KeySecret   string // HMAC secret for per-container keys
	Image       string
	Network     string
	Port        int
	Policies    map[string]Policy
	StartWait   time.Duration
	IdleTimeout time.Duration
	MaxRunning  int
	Docker      *dockerapi.Client

	// AdminKey gates the /admin network-policy API. It must differ from APIKey
	// and be at least 32 characters. Empty, together with a nil NetPolicy,
	// disables the admin surface (it returns 404).
	AdminKey string
	// NetPolicy is the runtime network-policy store the admin API reads and
	// writes. Required if AdminKey is set, forbidden otherwise.
	NetPolicy *netpolicy.Store
	// ControlKey gates the /control/v1 provisioning API used by the termiplus
	// MCP server. It must be at least 32 characters and differ from APIKey and
	// AdminKey. Empty disables the control surface (it returns 404).
	ControlKey string
	// ForwarderDNS, when set, pins every terminal to this resolver address via
	// HostConfig.Dns (the internal forwarder). The socket proxy accepts only
	// this one address. Empty leaves terminals on Docker's embedded resolver.
	ForwarderDNS string
	// OfflineNetwork is the Docker internal network (no route out) that
	// "egress": "offline" policies join. Empty: offline policies are refused.
	OfflineNetwork string
	// BackupDir stores snapshots and archived homes (control API). Empty
	// disables them; downloads of the current home still work.
	BackupDir string
	// SnapshotKeep is how many snapshots per home are kept (default 5).
	SnapshotKeep int
	// AllowHomeRemove mirrors the socket proxy's ALLOW_HOME_REMOVE=1. It does
	// not grant anything (the proxy decides); it lets the factory reset
	// (wipe_home) refuse up front with a clear error instead of stopping
	// workspaces and taking a snapshot before the proxy denies the removal.
	AllowHomeRemove bool

	// ExportTimeout bounds one home export (download, backup). Default 2h.
	ExportTimeout time.Duration
	// ExportMaxBytes caps the tar stream of one home export (download,
	// snapshot, archive). A home quota counts allocated blocks, so a sparse
	// file costs almost nothing there but its full apparent size here. 0 means
	// no cap.
	ExportMaxBytes int64
	// ExportConcurrency is how many home exports run at once across all users
	// (default 4); further ones wait, within their deadline. One active or
	// queued export per user is allowed; overlapping requests return 429.
	ExportConcurrency int
	// ExportIdleTimeout aborts a home export when no bytes reach the client
	// for this long, so a stalled reader releases the helper lock and slot
	// well before ExportTimeout. Default 1m; <=0 disables the idle bound.
	ExportIdleTimeout time.Duration

	// AddrFor maps a container name to host:port. Defaults to Docker DNS on
	// the sandbox network. Tests override it.
	AddrFor func(name string, port int) string
}

type Gateway struct {
	cfg Config
	mgr *manager
	// specPolicy maps every policy to the policy whose container answers
	// user-less spec requests for it (see specPolicies).
	specPolicy map[string]string
	backups    *backupStore // nil without BackupDir
	// pendingWS counts WebSocket upgrades that wait for their first frame
	// (maxPendingWS).
	pendingWS atomic.Int32
	// wsAuthWaitOverride shortens wsAuthWait in tests.
	wsAuthWaitOverride time.Duration
}

// The user-less "spec" identity serves Open WebUI's connection checks and
// tool-spec loading, which are sent without X-User-Id. It only ever answers
// the read-only paths in specPaths. GET /openapi.json always goes to it, with
// or without X-User-Id.
const specUser = "termiplus-spec"

var specPaths = map[string]bool{"/openapi.json": true, "/api/config": true, "/system": true}

// imageRef is a conservative image reference; the socket proxy decides which
// ones are actually allowed.
var imageRef = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)

func New(cfg Config) (*Gateway, error) {
	if len(cfg.APIKey) < 32 || len(cfg.KeySecret) < 32 {
		return nil, errors.New("API key and key secret must be at least 32 characters")
	}
	if _, ok := cfg.Policies["default"]; !ok {
		return nil, errors.New(`a policy named "default" is required`)
	}
	if (cfg.AdminKey == "") != (cfg.NetPolicy == nil) {
		return nil, errors.New("admin API needs both an admin key and a netpolicy store, or neither")
	}
	if cfg.AdminKey != "" {
		if len(cfg.AdminKey) < 32 {
			return nil, errors.New("admin API key must be at least 32 characters")
		}
		if subtle.ConstantTimeCompare([]byte(cfg.AdminKey), []byte(cfg.APIKey)) == 1 {
			return nil, errors.New("admin API key must differ from the connection API key")
		}
	}
	if cfg.ControlKey != "" {
		if len(cfg.ControlKey) < 32 {
			return nil, errors.New("control API key must be at least 32 characters")
		}
		if subtle.ConstantTimeCompare([]byte(cfg.ControlKey), []byte(cfg.APIKey)) == 1 ||
			(cfg.AdminKey != "" && subtle.ConstantTimeCompare([]byte(cfg.ControlKey), []byte(cfg.AdminKey)) == 1) {
			return nil, errors.New("control API key must differ from the connection and admin keys")
		}
	}
	if cfg.OfflineNetwork != "" && cfg.OfflineNetwork == cfg.Network {
		return nil, errors.New("offline network must differ from the sandbox network")
	}
	for name, p := range cfg.Policies {
		if !naming.PolicyName.MatchString(name) {
			return nil, fmt.Errorf("invalid policy name %q", name)
		}
		if p.Home != "" && !naming.PolicyName.MatchString(p.Home) {
			return nil, fmt.Errorf("policy %s: invalid home %q", name, p.Home)
		}
		if err := checkDisplayText(p.Label, maxPolicyLabel); err != nil {
			return nil, fmt.Errorf("policy %s: label %w", name, err)
		}
		if err := checkDisplayText(p.Description, maxPolicyDescription); err != nil {
			return nil, fmt.Errorf("policy %s: description %w", name, err)
		}
		if p.Runtime == "" || p.MemoryMB <= 0 || p.CPUs <= 0 || p.Pids <= 0 {
			return nil, fmt.Errorf("policy %s: runtime, memory_mb, cpus and pids are required", name)
		}
		switch p.Storage {
		case "":
			p.Storage = storagePersistent
		case storagePersistent, storageEphemeral:
		default:
			return nil, fmt.Errorf("policy %s: storage must be %q or %q", name, storagePersistent, storageEphemeral)
		}
		if p.IdleTimeout != "" {
			d, err := time.ParseDuration(p.IdleTimeout)
			if err != nil || d < time.Minute {
				return nil, fmt.Errorf("policy %s: idle_timeout must be a duration of at least 1m", name)
			}
			p.idle = d
		}
		if p.Image != "" && !imageRef.MatchString(p.Image) {
			return nil, fmt.Errorf("policy %s: invalid image %q", name, p.Image)
		}
		switch p.Egress {
		case "", egressInternet:
		case egressOffline:
			// Fail closed: an offline policy without its network would
			// otherwise land on the sandbox network with internet access.
			if cfg.OfflineNetwork == "" {
				return nil, fmt.Errorf("policy %s: egress %q needs OFFLINE_NETWORK", name, egressOffline)
			}
		default:
			return nil, fmt.Errorf("policy %s: egress must be %q or %q", name, egressInternet, egressOffline)
		}
		if p.MaxPerUser < 0 {
			return nil, fmt.Errorf("policy %s: max_per_user must be positive", name)
		}
		if p.Locale != "" && !localeRe.MatchString(p.Locale) {
			return nil, fmt.Errorf("policy %s: locale must look like de_DE.UTF-8", name)
		}
		if p.Keyboard != "" && !keyboardRe.MatchString(p.Keyboard) {
			return nil, fmt.Errorf("policy %s: keyboard must be a layout like de", name)
		}
		if (p.Keyboard != "" || p.Record) && !p.Desktop {
			return nil, fmt.Errorf("policy %s: keyboard and record need desktop", name)
		}
		if p.DesktopSize != "" && !p.Desktop {
			return nil, fmt.Errorf("policy %s: desktop_size needs desktop", name)
		}
		if p.DesktopSizeChoice && (!p.Desktop || p.Storage == storageEphemeral) {
			return nil, fmt.Errorf("policy %s: desktop_size_choice needs a persistent desktop", name)
		}
		if p.Desktop {
			if _, _, err := parseDesktopSize(p.DesktopSize); err != nil {
				return nil, fmt.Errorf("policy %s: %w", name, err)
			}
			if p.DesktopSize == "" {
				p.DesktopSize = defaultDesktopSize
			}
		}
		cfg.Policies[name] = p
	}
	if cfg.ExportTimeout <= 0 {
		cfg.ExportTimeout = 2 * time.Hour
	}
	if cfg.ExportMaxBytes < 0 {
		return nil, errors.New("export max bytes must not be negative")
	}
	if cfg.ExportConcurrency <= 0 {
		cfg.ExportConcurrency = 4
	}
	if cfg.ExportIdleTimeout == 0 {
		cfg.ExportIdleTimeout = time.Minute
	}
	if cfg.AddrFor == nil {
		cfg.AddrFor = func(name string, port int) string { return net.JoinHostPort(name, strconv.Itoa(port)) }
	}
	m := &manager{
		docker:         cfg.Docker,
		image:          cfg.Image,
		network:        cfg.Network,
		port:           cfg.Port,
		keySecret:      []byte(cfg.KeySecret),
		startWait:      cfg.StartWait,
		idle:           cfg.IdleTimeout,
		maxRunning:     cfg.MaxRunning,
		policies:       cfg.Policies,
		addrFor:        cfg.AddrFor,
		forwarderDNS:   cfg.ForwarderDNS,
		offlineNetwork: cfg.OfflineNetwork,
		exportLimits: exportLimits{
			timeout:  cfg.ExportTimeout,
			idle:     cfg.ExportIdleTimeout,
			maxBytes: cfg.ExportMaxBytes,
			slots:    make(chan struct{}, cfg.ExportConcurrency),
		},
		instances: map[string]*instance{},
		locks:     map[string]*sync.Mutex{},
	}
	g := &Gateway{cfg: cfg, mgr: m, specPolicy: specPolicies(cfg.Policies)}
	if cfg.BackupDir != "" {
		b, err := newBackupStore(cfg.BackupDir, cfg.SnapshotKeep)
		if err != nil {
			return nil, err
		}
		g.backups = b
		m.sizes = openDesktopSizes(cfg.BackupDir)
	}
	return g, nil
}

// specPolicies shares discovery only across equal runtime, image, egress,
// desktop/browser feature flags and desktop size. Otherwise discovery could
// advertise another policy's capabilities or screen. Prefer default, then persistent policies, then name.
func specPolicies(policies map[string]Policy) map[string]string {
	rank := func(name string) string {
		switch {
		case name == "default":
			return "0"
		case !policies[name].ephemeral():
			return "1" + name
		}
		return "2" + name
	}
	type specKey struct {
		runtime, image, network string
		desktop                 bool
		desktopSize             string
	}
	key := func(p Policy) specKey { return specKey{p.Runtime, p.Image, p.Egress, p.Desktop, p.DesktopSize} }
	best := map[specKey]string{}
	for name, p := range policies {
		if cur, ok := best[key(p)]; !ok || rank(name) < rank(cur) {
			best[key(p)] = name
		}
	}
	out := make(map[string]string, len(policies))
	for name, p := range policies {
		out[name] = best[key(p)]
	}
	return out
}

// Run starts background work (adopting running containers, idle reaper).
func (g *Gateway) Run(ctx context.Context) {
	g.mgr.adopt(ctx)
	go g.mgr.runReaper(ctx, time.Minute)
	go g.mgr.watchImages(ctx, time.Minute)
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if r.URL.RawPath != "" && strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
		httpError(w, http.StatusBadRequest, "encoded slashes not allowed")
		return
	}
	// Reject non-canonical paths (".." segments, "//") before the policy split
	// and the /api/v1 denylist below. net/http does not collapse "..", so
	// "/x/../api/v1/policies" would otherwise skip the denylist and be
	// forwarded verbatim to the terminal, which may normalize it back to the
	// blocked admin path. A single trailing slash is allowed. Mirrors the
	// sibling check in the socket proxy.
	if clean := path.Clean(r.URL.Path); clean != r.URL.Path && clean+"/" != r.URL.Path {
		httpError(w, http.StatusBadRequest, "non-canonical path")
		return
	}

	// The admin network-policy API has its own key and is not a terminal
	// policy; handle it before the policy split and the per-user bearer check.
	if g.serveAdmin(w, r) {
		return
	}
	// Likewise the MCP control API: its own key, handled before routing.
	if g.serveControl(w, r) {
		return
	}

	policyName, rest, ok := splitPolicy(r.URL.Path)
	if !ok {
		httpError(w, http.StatusNotFound, "unknown policy")
		return
	}
	pol, ok := g.cfg.Policies[policyName]
	if !ok {
		httpError(w, http.StatusNotFound, "unknown policy")
		return
	}

	ws := isWebSocket(r)
	// Open WebUI shows one schema per connection to every user, so it names no
	// fixed screen size when users choose it. Decided on the requested policy,
	// before a spec request moves to a shared one.
	anySize := g.mgr.sizeChoosable(pol)
	// WebSocket auth happens in the first message (Open WebUI protocol);
	// everything else must carry the bearer key.
	if !ws && !g.checkBearer(r) {
		denylog.Log(r, "missing or wrong bearer key")
		httpError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	// We are a plain terminal from Open WebUI's point of view, not an
	// orchestrator, so the policies admin API does not exist here.
	if strings.HasPrefix(rest, "/api/v1/") {
		httpError(w, http.StatusNotFound, "not found")
		return
	}

	userID, ok := oneHeader(r.Header, "X-User-Id")
	if !ok {
		denylog.Log(r, "duplicate X-User-Id header")
		httpError(w, http.StatusBadRequest, "duplicate X-User-Id header")
		return
	}
	if userID == "" {
		switch {
		case !ws && r.Method == http.MethodGet && rest == "/health":
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			return
		case !ws && r.Method == http.MethodGet && specPaths[rest]:
			userID = specUser
		default:
			denylog.Log(r, "no X-User-Id header")
			httpError(w, http.StatusBadRequest, "X-User-Id header required")
			return
		}
	}
	if !naming.UserID.MatchString(userID) || (userID == specUser && r.Header.Get("X-User-Id") != "") {
		denylog.Log(r, "invalid X-User-Id")
		httpError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	// The tool schema is shared state: Open WebUI can cache it per
	// connection and show it to every user. A user controls the processes in
	// their own container, so only the spec container may answer it, also
	// when the request names a user.
	if !ws && r.Method == http.MethodGet && rest == "/openapi.json" {
		userID = specUser
	}

	// For ephemeral policies the chat decides which sandbox is used: every
	// chat gets its own fresh container. Persistent policies ignore it.
	sessionID, ok := oneHeader(r.Header, "X-Session-Id")
	if !ok {
		denylog.Log(r, "duplicate X-Session-Id header")
		httpError(w, http.StatusBadRequest, "duplicate X-Session-Id header")
		return
	}
	switch {
	case userID == specUser:
		sessionID = "spec"
		if shared, ok := g.specPolicy[policyName]; ok {
			policyName, pol = shared, g.cfg.Policies[shared]
		}
	case sessionID == "":
		sessionID = "nochat"
	case !naming.UserID.MatchString(sessionID):
		denylog.Log(r, "invalid X-Session-Id")
		httpError(w, http.StatusBadRequest, "invalid session id")
		return
	}

	if ws {
		g.serveWebSocket(w, r, userID, sessionID, policyName, pol, rest)
		return
	}

	inst, release, err := g.mgr.acquire(r.Context(), userID, sessionID, policyName, pol)
	if err != nil {
		g.ensureError(w, userID, policyName, err)
		return
	}
	// Deferred: the proxy panics when a transfer breaks off.
	defer release()
	g.proxyHTTP(w, r, inst, rest, anySize)
}

func (g *Gateway) ensureError(w http.ResponseWriter, userID, policy string, err error) {
	log.Printf("ensure %q/%q: %q", userID, policy, err)
	g.mgr.stats.startFailures.Add(1)
	switch {
	case errors.Is(err, errCapacity):
		g.mgr.stats.capacityRefusals.Add(1)
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	case errors.Is(err, errUserLimit):
		httpError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	httpError(w, http.StatusBadGateway, unavailable(err))
}

func (g *Gateway) checkBearer(r *http.Request) bool {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	h := vals[0]
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	return g.tokenOK(strings.TrimSpace(h[len(prefix):]))
}

// oneHeader returns a header's value if it was sent at most once. A repeated
// header is refused (ok false): a proxy in front may read a different copy
// than Header.Get does, so the two would disagree about who is asking.
func oneHeader(h http.Header, name string) (string, bool) {
	switch vals := h.Values(name); len(vals) {
	case 0:
		return "", true
	case 1:
		return vals[0], true
	}
	return "", false
}

func (g *Gateway) tokenOK(tok string) bool {
	return subtle.ConstantTimeCompare([]byte(tok), []byte(g.cfg.APIKey)) == 1
}

func (g *Gateway) proxyHTTP(w http.ResponseWriter, r *http.Request, inst *instance, rest string, anySize bool) {
	// Open WebUI loads /system for each chat with the user's id, so the desktop
	// size of this user goes there. Never for the spec container.
	screen := r.Method == http.MethodGet && rest == "/system" && inst.desktop && inst.userID != specUser
	target := &url.URL{Scheme: "http", Host: inst.addr}
	rp := &httputil.ReverseProxy{
		Transport: terminalTransport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = rest
			pr.Out.URL.RawPath = ""
			pr.Out.Host = inst.addr
			pr.Out.Header.Set("Authorization", "Bearer "+inst.key)
			// The workspace is untrusted: it must never see a service key,
			// even one a client sent by mistake.
			for _, h := range []string{"Cookie", "X-Proxy-Token", controlKeyHeader, adminKeyHeader} {
				pr.Out.Header.Del(h)
			}
			if (r.Method == http.MethodGet && rest == "/openapi.json") || screen {
				pr.Out.Header.Set("Accept-Encoding", "identity")
			}
		},
		ModifyResponse: func(response *http.Response) error {
			confineLocation(response.Header, inst.addr, policyPrefix(r.URL.Path))
			if r.Method == http.MethodGet && rest == "/openapi.json" {
				return describeDesktopActions(response, inst.desktopSize, anySize)
			}
			if screen {
				return describeDesktopScreen(response, inst.desktopSize)
			}
			return nil
		},
		FlushInterval: -1, // stream command output immediately
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("proxy %q: %q", inst.name, err)
			g.mgr.invalidate(inst.name)
			httpError(w, http.StatusBadGateway, "terminal unavailable")
		},
	}
	rp.ServeHTTP(w, r)
}

// confineLocation keeps a terminal's redirect inside the terminal. A Location
// that names the terminal's own address becomes a path; a path gets the
// request's /p/<policy> prefix back, so following it reaches the same
// workspace and not the default one. A Location that names any
// other host, or that a client could read as another host ("//x", "/\x",
// control characters), is removed. Open WebUI reads gateway answers from its
// backend; if that client follows redirects, a passed-through absolute
// Location would let a workspace point it at internal addresses.
func confineLocation(h http.Header, terminalAddr, prefix string) {
	loc := h.Values("Location")
	if len(loc) == 0 {
		return
	}
	h.Del("Location")
	if len(loc) != 1 {
		return
	}
	if v, ok := terminalRedirect(loc[0], terminalAddr, prefix); ok {
		h.Set("Location", v)
	}
}

// policyPrefix is the /p/<policy> part of a gateway path, or "" for a path
// that uses the default policy without a prefix.
func policyPrefix(p string) string {
	if !strings.HasPrefix(p, "/p/") {
		return ""
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(p, "/p/"), "/")
	return "/p/" + name
}

func terminalRedirect(v, terminalAddr, prefix string) (string, bool) {
	if v == "" || strings.ContainsAny(v, "\\") {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(v)
	if err != nil || u.User != nil || u.Opaque != "" {
		return "", false
	}
	if u.Scheme != "" || u.Host != "" {
		if !strings.EqualFold(u.Scheme, "http") || !strings.EqualFold(u.Host, terminalAddr) {
			return "", false
		}
		u.Scheme, u.Host = "", ""
		if u.Path == "" {
			u.Path = "/"
		}
	}
	out := u.String()
	if strings.HasPrefix(out, "//") {
		return "", false
	}
	if strings.HasPrefix(out, "/") {
		out = prefix + out
	}
	return out, true
}

// splitPolicy turns /p/<policy>/rest into (policy, /rest). Paths without the
// prefix use the "default" policy.
func splitPolicy(p string) (string, string, bool) {
	if !strings.HasPrefix(p, "/p/") {
		return "default", p, true
	}
	tail := strings.TrimPrefix(p, "/p/")
	name, rest, _ := strings.Cut(tail, "/")
	if !naming.PolicyName.MatchString(name) {
		return "", "", false
	}
	return name, "/" + rest, true
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"detail": msg})
}

// Limits for a policy's display texts (bytes).
const (
	maxPolicyLabel       = 60
	maxPolicyDescription = 300
)

// checkDisplayText accepts short, printable UTF-8 text for the console.
func checkDisplayText(s string, limit int) error {
	if len(s) > limit {
		return fmt.Errorf("must be at most %d bytes", limit)
	}
	if !utf8.ValidString(s) {
		return errors.New("must be valid UTF-8")
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}
