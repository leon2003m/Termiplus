package mcp

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"termiplus/internal/denylog"
)

// The management UI is a small web console on its own listener (UI_LISTEN_ADDR)
// under /ui/. Browsers reach it only through the sign-in proxy (desk-auth,
// oauth2-proxy cookie flow), which forwards the OIDC subject and groups; the
// subject is mapped to the Open WebUI user via the IdentityStore. Every action
// goes through the same tools, RBAC and entitlements as the MCP server. The
// person clicking is the human in the loop, so consequential actions are sent
// as confirmed after the page has asked them (an in-page dialog).
//
// Cross-site request forgery: the session cookie is SameSite=Lax, and every
// non-GET request must carry X-Termiplus-UI and a same-origin Origin header,
// which a foreign page cannot send without a CORS preflight this server never
// answers.

//go:embed ui
var uiFiles embed.FS

const uiPrefix = "/ui/"

const uiCSRFHeader = "X-Termiplus-UI"

// UI serves the management console.
type UI struct {
	srv    *Server
	ids    *IdentityStore
	static http.Handler
}

// NewUI returns the management UI for srv. ids maps browser identities (OIDC
// subjects) to Open WebUI users.
func NewUI(srv *Server, ids *IdentityStore) *UI {
	sub, _ := fs.Sub(uiFiles, "ui")
	return &UI{srv: srv, ids: ids, static: http.StripPrefix(uiPrefix, http.FileServer(http.FS(sub)))}
}

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")

	switch {
	case r.URL.Path == "/healthz":
		uiJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case strings.HasPrefix(r.URL.Path, uiPrefix+"api/"):
		u.api(w, r, strings.TrimPrefix(r.URL.Path, uiPrefix+"api/"))
	case strings.HasPrefix(r.URL.Path, uiPrefix) && r.Method == http.MethodGet:
		u.static.ServeHTTP(w, r)
	default:
		uiError(w, http.StatusNotFound, "not found")
	}
}

func (u *UI) api(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodGet && (r.Header.Get(uiCSRFHeader) != "1" || !sameOrigin(r, u.srv.uiBase)) {
		uiError(w, http.StatusForbidden, "cross-site request refused")
		return
	}
	// Identity comes from the sign-in proxy only (it overwrites client copies).
	p, err := u.srv.identity().Authenticate(r)
	if err != nil {
		denylog.Log(r, "console: no valid identity")
		uiError(w, http.StatusUnauthorized, "not signed in")
		return
	}
	owui, known := u.ids.Lookup(p.UserID)

	if rest == "me" && r.Method == http.MethodGet {
		uiJSON(w, http.StatusOK, map[string]any{"linked": known, "roles": nonNil(p.Roles), "home_remove": u.srv.homeRemove})
		return
	}
	// Admin pages manage the deployment, not the admin's own sessions, so they
	// need the role but no Open WebUI link.
	if what, ok := strings.CutPrefix(rest, "admin/"); ok {
		u.admin(w, r, p, what)
		return
	}
	if !known {
		uiError(w, http.StatusConflict, "your sign-in is not linked to an Open WebUI user yet: use the termiplus tool in Open WebUI once")
		return
	}
	p = Principal{UserID: owui, Roles: p.Roles}
	if r.Method == http.MethodPost {
		// As in the gateway: a started change finishes, and its audit entry
		// tells the real result, also when the browser loses the connection.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Hour)
		defer cancel()
		r = r.WithContext(ctx)
	}

	switch {
	case rest == "workspaces" && r.Method == http.MethodGet:
		u.run(w, r, p, "list_workspaces", nil)
	case rest == "sessions" && r.Method == http.MethodGet:
		u.run(w, r, p, "list_sessions", nil)
	case rest == "sessions" && r.Method == http.MethodPost:
		var req struct {
			Workspace  string `json:"workspace"`
			Persistent bool   `json:"persistent"`
			Label      string `json:"label"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			uiError(w, http.StatusBadRequest, "invalid request")
			return
		}
		u.run(w, r, p, "request_session", map[string]any{
			"workspace": req.Workspace, "persistent": req.Persistent, "label": req.Label, "_confirmed": true,
		})
	case strings.HasPrefix(rest, "workspaces/") && r.Method == http.MethodGet:
		u.download(w, r, p, strings.TrimPrefix(rest, "workspaces/"))
	case strings.HasPrefix(rest, "sessions/") && strings.HasSuffix(rest, "/reset") && r.Method == http.MethodPost:
		u.run(w, r, p, "reset_workspace", map[string]any{
			"session_id": strings.TrimSuffix(strings.TrimPrefix(rest, "sessions/"), "/reset"), "_confirmed": true,
		})
	case strings.HasPrefix(rest, "sessions/") && strings.HasSuffix(rest, "/wipe-home") && r.Method == http.MethodPost:
		// The factory reset. It lives here because chat hosts may drop the
		// panel's confirmation; the person clicking is the human in the loop.
		// The deployment setting is checked here too (the gateway also refuses).
		id := strings.TrimSuffix(strings.TrimPrefix(rest, "sessions/"), "/wipe-home")
		if id == "" || strings.Contains(id, "/") {
			uiError(w, http.StatusNotFound, "not found")
			return
		}
		if !u.srv.homeRemove {
			uiError(w, http.StatusNotFound, "not found")
			return
		}
		u.run(w, r, p, "wipe_home", map[string]any{"session_id": id, "_confirmed": true})
	case strings.HasPrefix(rest, "snapshots/") && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		// snapshots/<workspace> (GET list, POST create) and
		// snapshots/<workspace>/<id>/restore (POST)
		parts := strings.Split(strings.TrimPrefix(rest, "snapshots/"), "/")
		args := map[string]any{"workspace": parts[0], "_confirmed": true}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			args["action"] = "list"
		case len(parts) == 1:
			args["action"] = "create"
		case len(parts) == 3 && parts[2] == "restore" && r.Method == http.MethodPost:
			args["action"], args["snapshot_id"] = "restore", parts[1]
		default:
			uiError(w, http.StatusNotFound, "not found")
			return
		}
		// ?prune=<id>: the person agreed to delete this backup and older ones.
		if id := r.URL.Query().Get("prune"); args["action"] == "create" && snapshotIDPattern.MatchString(id) {
			args["_prune"] = id
		}
		u.run(w, r, p, "manage_snapshots", args)
	case strings.HasPrefix(rest, "snapshots/") && r.Method == http.MethodDelete:
		parts := strings.Split(strings.TrimPrefix(rest, "snapshots/"), "/")
		if len(parts) != 2 {
			uiError(w, http.StatusNotFound, "not found")
			return
		}
		u.run(w, r, p, "manage_snapshots", map[string]any{"workspace": parts[0], "action": "delete", "snapshot_id": parts[1], "_confirmed": true})
	case strings.HasPrefix(rest, "desktop-size/") && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		// desktop-size/<workspace> (GET shows, POST chooses)
		ws := strings.TrimPrefix(rest, "desktop-size/")
		if ws == "" || strings.Contains(ws, "/") {
			uiError(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method == http.MethodGet {
			u.run(w, r, p, "get_desktop_size", map[string]any{"workspace": ws})
			return
		}
		var req struct {
			Size string `json:"size"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || req.Size == "" || len(req.Size) > 16 {
			uiError(w, http.StatusBadRequest, "invalid request")
			return
		}
		u.run(w, r, p, "set_desktop_size", map[string]any{"workspace": ws, "size": req.Size, "_confirmed": true})
	case strings.HasPrefix(rest, "desktops/") && strings.HasSuffix(rest, "/preview") && r.Method == http.MethodGet:
		u.preview(w, r, p, strings.TrimSuffix(strings.TrimPrefix(rest, "desktops/"), "/preview"))
	case strings.HasPrefix(rest, "sessions/") && r.Method == http.MethodDelete:
		u.run(w, r, p, "destroy_session", map[string]any{
			"session_id": strings.TrimPrefix(rest, "sessions/"), "_confirmed": true,
		})
	default:
		uiError(w, http.StatusNotFound, "not found")
	}
}

// admin serves admin/netpolicy and admin/entitlements (GET shows, PUT
// replaces) and admin/audit (GET only). The tools check the admin role.
func (u *UI) admin(w http.ResponseWriter, r *http.Request, p Principal, what string) {
	tools := map[string][3]string{ // get tool, set tool, set argument
		"netpolicy":    {"get_network_policy", "set_network_policy", "policy"},
		"entitlements": {"get_entitlements", "set_entitlements", "entitlements"},
		"audit":        {"get_audit_log", "", ""},
	}
	if what == "departed" {
		args := map[string]any{"action": "list"}
		if r.Method == http.MethodPost {
			var req struct {
				Action   string `json:"action"`
				Username string `json:"username"`
			}
			dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				uiError(w, 400, "invalid request")
				return
			}
			args = map[string]any{"action": req.Action, "username": req.Username, "_confirmed": true}
		} else if r.Method != http.MethodGet {
			uiError(w, 405, "method not allowed")
			return
		}
		u.run(w, r, p, "manage_departed", args)
		return
	}
	t, ok := tools[what]
	switch {
	case !ok:
		uiError(w, http.StatusNotFound, "not found")
	case r.Method == http.MethodGet:
		u.run(w, r, p, t[0], nil)
	case r.Method == http.MethodPut && t[1] != "":
		var body map[string]any
		dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
		if err := dec.Decode(&body); err != nil || body == nil {
			uiError(w, http.StatusBadRequest, "a JSON object is required")
			return
		}
		u.run(w, r, p, t[1], map[string]any{t[2]: body, "_confirmed": true})
	default:
		uiError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (u *UI) run(w http.ResponseWriter, r *http.Request, p Principal, tool string, args map[string]any) {
	if args == nil {
		args = map[string]any{}
	}
	res, rerr := u.srv.invoke(r.Context(), p, tool, args)
	switch {
	case rerr != nil && rerr.Code == codeForbidden:
		uiError(w, http.StatusForbidden, rerr.Message)
	case rerr != nil:
		uiError(w, http.StatusBadRequest, rerr.Message)
	case res.IsError:
		// A gateway conflict (e.g. the backup limit) stays a 409, so the page
		// can tell it from other failures.
		status := http.StatusBadRequest
		var ge *gatewayError
		if errors.As(res.err, &ge) && ge.status == http.StatusConflict {
			status = http.StatusConflict
		}
		uiError(w, status, res.Content[0].Text)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, res.Content[0].Text)
	}
}

// sameOrigin reports whether the request has exactly one Origin header whose
// host matches the Host the browser addressed.
func sameOrigin(r *http.Request, expected string) bool {
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	o, err := url.Parse(origins[0])
	if err != nil || (o.Scheme != "http" && o.Scheme != "https") || o.Host == "" ||
		o.User != nil || (o.Path != "" && o.Path != "/") || o.RawQuery != "" || o.Fragment != "" {
		return false
	}
	if expected != "" {
		want, err := url.Parse(expected)
		if err != nil || want.Host == "" || (want.Scheme != "http" && want.Scheme != "https") {
			return false
		}
		return strings.EqualFold(o.Scheme, want.Scheme) && strings.EqualFold(o.Host, want.Host)
	}
	// Development/tests without a configured public URL use the request's
	// actual transport scheme and Host as a conservative fallback.
	if !strings.EqualFold(o.Host, r.Host) {
		return false
	}
	if r.TLS != nil {
		return strings.EqualFold(o.Scheme, "https")
	}
	return strings.EqualFold(o.Scheme, "http")
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func uiJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	writeBody(w, status, b)
}

func uiError(w http.ResponseWriter, status int, msg string) {
	uiJSON(w, status, map[string]string{"error": msg})
}

// download streams <workspace>/home/archive (the current home as a tar) or
// <workspace>/home/snapshots/<id> (a stored snapshot) to the browser.
func (u *UI) download(w http.ResponseWriter, r *http.Request, p Principal, rest string) {
	ws, sub, ok := strings.Cut(rest, "/home/")
	id := ""
	switch {
	case !ok:
		uiError(w, http.StatusNotFound, "not found")
		return
	case sub == "archive":
	case strings.HasPrefix(sub, "snapshots/") && snapshotIDPattern.MatchString(strings.TrimPrefix(sub, "snapshots/")):
		id = strings.TrimPrefix(sub, "snapshots/")
	default:
		uiError(w, http.StatusNotFound, "not found")
		return
	}
	hb, err := u.srv.homeBackend()
	if err != nil {
		uiError(w, http.StatusNotFound, err.Error())
		return
	}
	if err := u.srv.entitledWorkspace(r.Context(), p, ws); err != nil {
		uiError(w, http.StatusForbidden, err.Error())
		return
	}
	resp, err := hb.HomeDownload(r.Context(), p, ws, id)
	if err != nil {
		uiError(w, http.StatusBadGateway, clientError("home download", p.UserID, err))
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Disposition"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(http.StatusOK)
	// The gateway caps what it sends (EXPORT_MAX_BYTES). This is a second
	// cap in case that one is off or the gateway misbehaves. When it hits, or
	// when the gateway's answer breaks off, the connection is aborted, not
	// ended cleanly, so the client sees a failed download and not a short
	// archive that looks complete.
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxDownloadBytes))
	if err == nil && n >= maxDownloadBytes {
		if _, err = io.ReadFull(resp.Body, make([]byte, 1)); err == nil {
			err = errors.New("larger than the download limit")
		} else if err == io.EOF {
			err = nil
		}
	}
	if err != nil {
		log.Printf("home download by %q: %q (connection aborted)", p.UserID, err)
		panic(http.ErrAbortHandler)
	}
}

// maxDownloadBytes bounds one home or snapshot download through the console.
// It equals the gateway's fallback cap (defaultSnapshotStreamMax in
// internal/gateway/homes.go).
var maxDownloadBytes int64 = 64 << 30
