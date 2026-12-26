package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"termiplus/internal/denylog"
	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
)

// The control API is the provisioning surface the termiplus MCP server drives
// (docs/mcp.md): list workspaces, and list/create/destroy one user's sessions.
// It is gated by a dedicated control key on its own header - never the
// connection key Open WebUI holds - so only the MCP server, which verifies the
// caller's OIDC identity first, may act on behalf of an arbitrary X-User-Id.
// Without a configured key the whole surface returns 404.

const controlKeyHeader = "X-Control-Key"

const controlPrefix = "/control/v1/"

const maxControlBody = 16 << 10

// controlSessionPrefix marks ephemeral session ids minted by the control API,
// as opposed to Open WebUI chat ids, which are never echoed back.
const controlSessionPrefix = "mcp-"

type workspaceInfo struct {
	IdleSeconds int64  `json:"idle_seconds,omitempty"`
	Name        string `json:"name"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	Runtime     string `json:"runtime"`
	Persistent  bool   `json:"persistent"`
	Desktop     bool   `json:"desktop,omitempty"`
}

type sessionInfo struct {
	StartedAt     string `json:"started_at,omitempty"`
	LastActivity  string `json:"last_activity,omitempty"`
	IdleExpiresAt string `json:"idle_expires_at,omitempty"`
	IdleSeconds   int64  `json:"idle_seconds,omitempty"`
	ID            string `json:"session_id"` // container name
	Workspace     string `json:"workspace"`
	Persistent    bool   `json:"persistent"`
	Running       bool   `json:"running"`
	// TerminalPath is the gateway path that reaches the session; for an
	// ephemeral session TerminalSession must be sent as X-Session-Id.
	TerminalPath    string `json:"terminal_path,omitempty"`
	TerminalSession string `json:"terminal_session,omitempty"`
	Desktop         bool   `json:"desktop,omitempty"`
}

// withActivity adds observed activity and the native desktop capability.
func (m *manager) withActivity(s sessionInfo, pol Policy) sessionInfo {
	s.IdleSeconds = int64(m.idleFor(pol) / time.Second)
	m.mu.Lock()
	if inst := m.instances[s.ID]; inst != nil && s.Running {
		if !inst.startedAt.IsZero() {
			s.StartedAt = inst.startedAt.UTC().Format(time.RFC3339)
		}
		if !inst.lastUsed.IsZero() {
			s.LastActivity = inst.lastUsed.UTC().Format(time.RFC3339)
			if inst.ephemeral && !inst.busy() && inst.idle > 0 {
				s.IdleExpiresAt = inst.lastUsed.Add(inst.idle).UTC().Format(time.RFC3339)
			}
		}
	}
	m.mu.Unlock()
	if pol.Desktop {
		s.Desktop = true
	}
	return s
}

var (
	errNoSession = errors.New("no such session")
)

// finishPost lets a started change (wipe, restore, reset, backup) finish when
// the client goes away. Stopping a workspace removes a network interface, and a
// browser on the same host then drops its open requests. user/archive
// stays cancellable: the MCP server retries it.
func finishPost(r *http.Request) (*http.Request, context.CancelFunc) {
	if r.Method != http.MethodPost || r.URL.Path == controlPrefix+"user/archive" {
		return r, func() {}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Hour)
	return r.WithContext(ctx), cancel
}

// serveControl handles /control/v1/*. It returns true if it handled the request.
func (g *Gateway) serveControl(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != strings.TrimSuffix(controlPrefix, "/") && !strings.HasPrefix(r.URL.Path, controlPrefix) {
		return false
	}
	if g.cfg.ControlKey == "" {
		httpError(w, http.StatusNotFound, "not found")
		return true
	}
	if !keyMatches(r.Header.Values(controlKeyHeader), g.cfg.ControlKey) {
		denylog.Log(r, "missing or wrong control key")
		httpError(w, http.StatusUnauthorized, "unauthorized")
		return true
	}
	rest := strings.TrimPrefix(r.URL.Path, controlPrefix)

	if rest == "workspaces" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return true
		}
		writeJSON(w, http.StatusOK, g.workspaces())
		return true
	}

	// Everything below acts for one user.
	userID, ok := oneHeader(r.Header, "X-User-Id")
	if !ok || !naming.UserID.MatchString(userID) || userID == specUser {
		denylog.Log(r, "control: no valid X-User-Id")
		httpError(w, http.StatusBadRequest, "valid X-User-Id required")
		return true
	}
	r, cancel := finishPost(r)
	defer cancel()

	if ws, ok := strings.CutSuffix(strings.TrimPrefix(rest, "workspaces/"), "/desktop-size"); ok && strings.HasPrefix(rest, "workspaces/") {
		g.serveDesktopSize(w, r, userID, ws)
		return true
	}

	if ws, sub, ok := strings.Cut(strings.TrimPrefix(rest, "workspaces/"), "/home/"); ok && strings.HasPrefix(rest, "workspaces/") {
		g.serveHomeControl(w, r, userID, ws, sub)
		return true
	}

	switch {
	case rest == "user/archive" && r.Method == http.MethodPost:
		// Sizes first: the caller retries a failure, and a retry after the homes
		// were archived would store every kept home once more.
		if g.mgr.sizes != nil {
			if err := g.mgr.sizes.removeUser(userID); err != nil {
				log.Printf("archive user %q: desktop sizes kept: %q", userID, err)
				writeJSON(w, http.StatusBadGateway, map[string]any{"detail": "nothing is archived: the stored desktop sizes could not be removed: " + sizesErrorText(err), "homes": []ArchivedHome{}})
				return true
			}
		}
		res, err := g.archiveUser(r.Context(), userID)
		if err != nil {
			log.Printf("archive user %q: %q", userID, err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"detail": "could not archive all homes: " + homesErrorText(err), "homes": res})
			return true
		}
		log.Printf("archived user %q: %d home(s)", userID, len(res))
		writeJSON(w, http.StatusOK, map[string]any{"homes": res})
	case rest == "user/restore" && r.Method == http.MethodPost:
		if g.backups == nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"detail": "could not restore all homes: " + errNoBackups.Error(), "homes": []RestoredHome{}})
			return true
		}
		// The caller names the archives, from the answers to user/archive.
		// The gateway never picks one: an old archive may be stale.
		var req struct {
			Homes []ArchiveRef `json:"homes"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, maxControlBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || req.Homes == nil {
			httpError(w, http.StatusBadRequest, "a JSON body with the homes and backups to restore is required")
			return true
		}
		res, err := g.restoreUser(r.Context(), userID, req.Homes)
		if err != nil {
			log.Printf("restore user %q: %q", userID, err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"detail": "could not restore all homes: " + homesErrorText(err), "homes": res})
			return true
		}
		log.Printf("restore user %q: %q", userID, fmt.Sprint(res))
		writeJSON(w, http.StatusOK, map[string]any{"homes": res})
	case rest == "user/archives" && r.Method == http.MethodGet:
		if g.backups == nil {
			httpError(w, http.StatusNotFound, errNoBackups.Error())
			return true
		}
		out := map[string][]Backup{}
		for _, home := range g.mgr.homeNames() {
			list, err := g.backups.list(kindArchived, naming.Volume(userID, home))
			if err != nil {
				httpError(w, http.StatusInternalServerError, "could not list archives")
				return true
			}
			if len(list) > 0 {
				out[home] = list
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"archives": out})
	case strings.HasPrefix(rest, "user/"):
		httpError(w, http.StatusNotFound, "not found")
	case strings.HasPrefix(rest, "sessions/") && strings.HasSuffix(rest, "/reset") && r.Method == http.MethodPost:
		name := strings.TrimSuffix(strings.TrimPrefix(rest, "sessions/"), "/reset")
		s, err := g.reset(r.Context(), userID, name)
		switch {
		case errors.Is(err, errNoSession):
			httpError(w, http.StatusNotFound, "no such session")
		case err != nil:
			g.ensureError(w, userID, name, err)
		case s == nil:
			writeJSON(w, http.StatusOK, map[string]any{"reset": name, "note": "temporary sandbox removed; the next use starts a fresh one"})
		default:
			writeJSON(w, http.StatusOK, s)
		}
	case strings.HasPrefix(rest, "sessions/") && strings.HasSuffix(rest, "/wipe-home") && r.Method == http.MethodPost:
		name := strings.TrimSuffix(strings.TrimPrefix(rest, "sessions/"), "/wipe-home")
		s, snap, err := g.wipeHome(r.Context(), userID, name)
		switch {
		case errors.Is(err, errNoSession):
			httpError(w, http.StatusNotFound, "no such session")
		case errors.Is(err, errNotPersistent), errors.Is(err, errUnknownWorkspace):
			httpError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errHomeRemoveOff):
			httpError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errHomeRemoveDenied):
			httpError(w, http.StatusForbidden, fmt.Sprintf("%s (snapshot %s was taken first and is kept)", err.Error(), snap.ID))
		case errors.Is(err, errNoBackups), errors.Is(err, errNoHome):
			httpError(w, http.StatusConflict, "home not wiped: "+err.Error())
		case errors.Is(err, errWouldPrune):
			// A wipe cannot replace a backup, so only deleting one helps.
			httpError(w, http.StatusConflict, "home not wiped: the backup limit is reached: delete a backup first")
		case errors.Is(err, errExportTooLarge), errors.As(err, new(*unrestorableError)):
			// The mandatory snapshot would not be restorable.
			log.Printf("wipe home of %q: %q", userID, err)
			httpError(w, http.StatusConflict, "home not wiped: "+homesErrorText(err))
		case err != nil:
			g.ensureError(w, userID, name, err)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"session": s, "snapshot": snap})
		}
	case strings.HasPrefix(rest, "preview/"):
		g.servePreview(w, r, userID, strings.TrimPrefix(rest, "preview/"))
	case rest == "sessions" && r.Method == http.MethodGet:
		list, err := g.mgr.listUser(r.Context(), userID)
		if err != nil {
			httpError(w, http.StatusBadGateway, "could not list sessions")
			return true
		}
		writeJSON(w, http.StatusOK, list)
	case rest == "sessions" && r.Method == http.MethodPost:
		g.createSession(w, r, userID)
	case rest == "sessions":
		methodNotAllowed(w, "GET, POST")
	case strings.HasPrefix(rest, "sessions/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(rest, "sessions/")
		switch err := g.mgr.remove(r.Context(), userID, name); {
		case errors.Is(err, errNoSession):
			httpError(w, http.StatusNotFound, "no such session")
		case err != nil:
			httpError(w, http.StatusBadGateway, "could not remove session")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	case strings.HasPrefix(rest, "sessions/"):
		methodNotAllowed(w, "DELETE")
	default:
		httpError(w, http.StatusNotFound, "not found")
	}
	return true
}

// errInternalText is what a caller sees for an unexpected internal failure.
// The full error goes to the gateway log only: Docker and file system errors
// carry paths, container IDs and daemon messages.
const errInternalText = "internal error, see the gateway log"

// homesErrorText is the user-safe text for an archive or restore error.
// Deliberate refusals (sentinel errors) keep their text; anything else is
// replaced by errInternalText.
func homesErrorText(err error) string {
	var ue *unrestorableError
	switch {
	case errors.Is(err, errNoBackups):
		return errNoBackups.Error()
	case errors.Is(err, errExportTooLarge):
		return errExportTooLarge.Error()
	case errors.As(err, &ue):
		return ue.Error()
	case errors.Is(err, errRemovalUnknown):
		return errRemovalUnknown.Error()
	}
	return errInternalText
}

// sizesErrorText is the user-safe text for an error of the size store.
func sizesErrorText(err error) string {
	if errors.Is(err, errSizesBroken) {
		return errSizesBroken.Error()
	}
	return errInternalText
}

func (g *Gateway) workspaces() []workspaceInfo {
	out := make([]workspaceInfo, 0, len(g.cfg.Policies))
	for name, p := range g.cfg.Policies {
		out = append(out, workspaceInfo{Name: name, Label: p.Label, Description: p.Description, Runtime: p.Runtime, Persistent: !p.ephemeral(), Desktop: p.Desktop, IdleSeconds: int64(g.mgr.idleFor(p) / time.Second)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (g *Gateway) createSession(w http.ResponseWriter, r *http.Request, userID string) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxControlBody+1))
	if err != nil || len(data) > maxControlBody {
		httpError(w, http.StatusBadRequest, "could not read body")
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, fmt.Sprintf("invalid request: %v", err))
		return
	}
	// Only whitespace may follow the first JSON value.
	if _, err := dec.Token(); err != io.EOF {
		httpError(w, http.StatusBadRequest, "invalid request: unexpected data after the JSON value")
		return
	}
	pol, ok := g.cfg.Policies[req.Workspace]
	if !ok {
		httpError(w, http.StatusNotFound, "unknown workspace")
		return
	}
	// Ephemeral sessions are keyed by a session id (Open WebUI uses the chat);
	// a control-plane request gets a fresh random one.
	sessionID := ""
	if pol.ephemeral() {
		var buf [12]byte
		if _, err := rand.Read(buf[:]); err != nil {
			httpError(w, http.StatusInternalServerError, "could not create session id")
			return
		}
		sessionID = controlSessionPrefix + hex.EncodeToString(buf[:])
	}
	inst, err := g.mgr.ensure(r.Context(), userID, sessionID, req.Workspace, pol)
	if err != nil {
		g.ensureError(w, userID, req.Workspace, err)
		return
	}
	writeJSON(w, http.StatusCreated, g.mgr.withActivity(sessionInfo{
		ID:              inst.name,
		Workspace:       req.Workspace,
		Persistent:      !pol.ephemeral(),
		Running:         true,
		TerminalPath:    "/p/" + req.Workspace + "/",
		TerminalSession: sessionID,
	}, pol))
}

// listUser returns the user's terminal containers, running or stopped.
func (m *manager) listUser(ctx context.Context, userID string) ([]sessionInfo, error) {
	list, err := m.docker.List(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	known := map[string]string{} // container -> control-API session id
	for name, inst := range m.instances {
		if inst.controlSession != "" {
			known[name] = inst.controlSession
		}
	}
	m.mu.Unlock()
	out := []sessionInfo{}
	for _, c := range list {
		if len(c.Names) == 0 || c.Labels[naming.LabelUser] != userID {
			continue
		}
		name := strings.TrimPrefix(c.Names[0], "/")
		if !naming.IsManagedContainer(name) {
			continue
		}
		policy := c.Labels[naming.LabelPolicy]
		out = append(out, m.withActivity(sessionInfo{
			ID:              name,
			Workspace:       policy,
			Persistent:      c.Labels[naming.LabelStorage] != storageEphemeral,
			Running:         c.State == "running",
			TerminalPath:    "/p/" + policy + "/",
			TerminalSession: known[name],
		}, m.policies[policy]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// remove deletes one of the user's terminal containers. A persistent home
// volume is kept (the socket proxy never removes volumes). A container that
// does not exist or belongs to someone else is reported the same way, so the
// API does not reveal other users' sessions.
func (m *manager) remove(ctx context.Context, userID, name string) error {
	if !naming.IsManagedContainer(name) {
		return errNoSession
	}
	// A container that this gateway has locked before may be missing just now,
	// because it is being recreated (a desktop size change): look again once
	// the lock is free, instead of reporting that there is none.
	m.mu.Lock()
	_, locked := m.locks[name]
	m.mu.Unlock()
	if !locked {
		if err := m.checkSession(ctx, userID, name); err != nil {
			return err
		}
	}
	l := m.lockFor(name)
	l.Lock()
	defer l.Unlock()
	if err := m.checkSession(ctx, userID, name); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.instances, name)
	m.mu.Unlock()
	return m.docker.Remove(ctx, name)
}

// checkSession reports errNoSession unless the container exists and is the
// user's.
func (m *manager) checkSession(ctx context.Context, userID, name string) error {
	ct, err := m.docker.Inspect(ctx, name)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return errNoSession
	case err != nil:
		return err
	case ct.Config.Labels[naming.LabelUser] != userID:
		return errNoSession
	}
	return nil
}

// keyMatches requires exactly one header value equal to want (constant time).
func keyMatches(vals []string, want string) bool {
	return len(vals) == 1 && subtle.ConstantTimeCompare([]byte(vals[0]), []byte(want)) == 1
}
