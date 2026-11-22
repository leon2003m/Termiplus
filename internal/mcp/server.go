package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// protocolVersion is the MCP protocol revision this server speaks.
const protocolVersion = "2025-06-18"

// Server is the MCP control-plane server. It speaks JSON-RPC 2.0 over HTTP POST.
type Server struct {
	auth    Authenticator
	backend Backend
	version string
	tools   []tool
	ent     atomic.Pointer[Entitlements]
	entPath string // where set_entitlements persists; "" makes them read-only
	ids     *IdentityStore
	// dir backs manage_user / manage_group; nil leaves them unconfigured.
	dir         Directory
	groupPrefix string
	auditLog    *AuditLog // nil: calls are not recorded (WithAuditLog)
	uiBase      string    // browser-facing console base URL, for download links
	desktopBase string    // browser-facing desktop origin, for share links
	shares      *ShareStore
	noSharing   bool // DisableSharing: no share tool, store, console route or panel button
	homeRemove  bool // WithHomeRemove: the deployment allows the factory reset (ALLOW_HOME_REMOVE=1); only the panel button follows it
	departed    *departed
	roles       *RoleMap // nil: exact group names (WithRoles)
}

// NewServer builds the server with its fixed tool surface.
func NewServer(auth Authenticator, backend Backend, version string) *Server {
	s := &Server{auth: auth, backend: backend, version: version}
	s.noSharing = !sharingCompiled
	s.assembleTools()
	return s
}

// assembleTools builds the tool list. share_desktop is registered only when
// sharing is enabled, so a disabled server cannot invoke or list it.
func (s *Server) assembleTools() {
	s.tools = s.buildTools()
	extras := [][]tool{s.homeTools()}
	if !s.noSharing {
		extras = append(extras, s.shareTools())
	}
	extras = append(extras, s.departedTools(), []tool{s.appTool()})
	for _, extra := range extras {
		s.tools = append(s.tools, extra...)
	}
}

// DisableSharing is the screen-sharing kill-switch (MCP_SHARES=off). It
// unregisters share_desktop and makes WithShares a no-op. Call it before
// serving and before WithShares.
func (s *Server) DisableSharing() *Server {
	s.noSharing = true
	s.shares = nil
	s.assembleTools()
	return s
}

// WithHomeRemove tells the panel whether the deployment allows the factory
// reset (ALLOW_HOME_REMOVE=1, the same setting the gateway and the socket
// proxy read). It only controls whether the panel offers the action; the
// gateway refuses it on its own when it is off.
func (s *Server) WithHomeRemove(on bool) *Server {
	s.homeRemove = on
	return s
}

// SharingEnabled reports whether the share subsystem is wired into s.
func (s *Server) SharingEnabled() bool { return !s.noSharing }

// WithRoles maps the organisation's groups onto termiplus's roles for the
// management UI, desktop and port-forward handlers. The MCP endpoint's own
// Authenticator must be given the same RoleMap.
func (s *Server) WithRoles(m *RoleMap) *Server {
	s.roles = m
	return s
}

// identity is the authenticator of the browser-facing handlers: identity from
// the sign-in proxy only, with this server's role mapping.
func (s *Server) identity() ProxyHeaderAuthenticator {
	if s == nil {
		return ProxyHeaderAuthenticator{}
	}
	return ProxyHeaderAuthenticator{Roles: s.roles}
}

// WithEntitlements restricts which workspaces callers may see and launch.
// Without it every workspace is open to every authenticated caller.
func (s *Server) WithEntitlements(e *Entitlements) *Server {
	s.ent.Store(e)
	return s
}

// WithEntitlementsFile loads a required, explicit policy. Missing or invalid
// policy must never silently turn a proxy-auth deployment into allow-all.
func (s *Server) WithEntitlementsFile(path string) (*Server, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read entitlements %s: %w", path, err)
	}
	e, err := ParseEntitlements(data)
	if err != nil {
		return nil, err
	}
	if err := s.validateEntitlements(context.Background(), e); err != nil {
		return nil, err
	}
	s.ent.Store(e)
	s.entPath = path
	return s, nil
}

func (s *Server) entitlements() *Entitlements { return s.ent.Load() }

// validateEntitlements rejects stale or misspelled workspace names before a
// policy is persisted. Failure to query the backend also fails closed.
func (s *Server) validateEntitlements(ctx context.Context, e *Entitlements) error {
	all, err := s.backend.ListWorkspaces(ctx, Principal{})
	if err != nil {
		return fmt.Errorf("validate entitlements against configured workspaces: %w", err)
	}
	known := make(map[string]bool, len(all))
	for _, w := range all {
		known[w.Name] = true
	}
	for name := range e.Workspaces {
		if !known[name] {
			return fmt.Errorf("entitlements: unknown workspace %q", name)
		}
	}
	return nil
}

var errSessionNotFound = errors.New("session not found")

// entitledSession checks the current entitlement for a user's active session.
// The backend scopes the list to p.UserID; unknown sessions are reported
// separately so the gateway can preserve its non-disclosing start-page behavior.
func (s *Server) entitledSession(ctx context.Context, p Principal, id string) error {
	sessions, err := s.backend.ListSessions(ctx, p)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}
	for _, session := range sessions {
		if session.ID == id {
			if !s.entitlements().Allowed(p, session.Workspace) {
				return fmt.Errorf("you are no longer entitled to workspace %q", session.Workspace)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %q", errSessionNotFound, id)
}

// filterSessions hides sessions whose workspace is no longer entitled.
func (s *Server) filterSessions(p Principal, sessions []Session) []Session {
	out := make([]Session, 0, len(sessions))
	for _, session := range sessions {
		if s.entitlements().Allowed(p, session.Workspace) {
			out = append(out, session)
		}
	}
	return out
}

// setEntitlements validates raw like the file, persists it atomically and
// only then applies it.
func (s *Server) setEntitlements(raw []byte) (*Entitlements, error) {
	if s.entPath == "" {
		return nil, errors.New("entitlements are not editable on this server (no MCP_ENTITLEMENTS_FILE)")
	}
	e, err := ParseEntitlements(raw)
	if err != nil {
		return nil, err
	}
	if err := s.validateEntitlements(context.Background(), e); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(s.entPath, append(e.marshal(), '\n')); err != nil {
		return nil, fmt.Errorf("save entitlements: %w", err)
	}
	s.ent.Store(e)
	return e, nil
}

// WithIdentities makes the server remember which Open WebUI user each OIDC
// subject belongs to, for the management UI.
func (s *Server) WithIdentities(ids *IdentityStore) *Server {
	s.ids = ids
	return s
}

// tool is one MCP tool: its schema, UI hints, the RBAC/confirmation gate and the
// handler. gate reports whether the call is allowed for this principal+args and
// whether it needs explicit human confirmation; handle does the work.
type tool struct {
	name        string
	description string
	inputSchema string
	readOnly    bool
	destructive bool
	gate        func(p Principal, args map[string]any) (needConfirm bool, err error)
	// confirmIf, when set, may require a confirmation the gate did not, from
	// state only the backend knows (e.g. a create that would prune).
	confirmIf func(ctx context.Context, p Principal, args map[string]any) bool
	handle    func(ctx context.Context, p Principal, args map[string]any) (any, error)
}

// --- JSON-RPC 2.0 wire types -------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// JSON-RPC / MCP error codes.
const (
	codeParse           = -32700
	codeInvalidRequest  = -32600
	codeMethodNotFound  = -32601
	codeInvalidParams   = -32602
	codeInternal        = -32603
	codeUnauthenticated = -32001
	codeForbidden       = -32003
	codeConfirmRequired = -32010
)

// --- MCP result types --------------------------------------------------------

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content           []contentBlock  `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

type toolAnnotations struct {
	Title                string `json:"title,omitempty"`
	ReadOnlyHint         bool   `json:"readOnlyHint,omitempty"`
	DestructiveHint      bool   `json:"destructiveHint,omitempty"`
	RequiresConfirmation bool   `json:"requiresConfirmation,omitempty"` // non-standard hint for the OWUI plugin
}

type toolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
	Meta        map[string]any  `json:"_meta,omitempty"`
}

// ServeHTTP dispatches a single JSON-RPC request per POST.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		s.write(w, &rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeInvalidRequest, Message: "POST required"}})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.write(w, &rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeParse, Message: "read body"}})
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.write(w, &rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeParse, Message: "invalid JSON"}})
		return
	}
	if req.JSONRPC != "2.0" {
		s.write(w, &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: codeInvalidRequest, Message: "jsonrpc must be 2.0"}})
		return
	}

	if len(req.ID) == 0 || string(req.ID) == "null" {
		// A JSON-RPC notification gets no response body (Streamable HTTP: 202).
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := &rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = s.initialize()
	case "tools/list":
		resp.Result = map[string]any{"tools": s.listTools()}
	case "tools/call":
		result, rerr := s.callTool(r, req.Params)
		if rerr != nil {
			resp.Error = rerr
		} else {
			resp.Result = result
		}
	case "resources/list", "resources/read", "resources/templates/list":
		result, rerr := s.handleResources(r, req.Method, req.Params)
		if rerr != nil {
			resp.Error = rerr
		} else {
			resp.Result = result
		}
	case "ping":
		resp.Result = map[string]any{}
	default:
		resp.Error = &rpcError{Code: codeMethodNotFound, Message: "unknown method " + req.Method}
	}
	s.write(w, resp)
}

func (s *Server) initialize() map[string]any {
	return map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"tools":      map[string]any{},
			"resources":  map[string]any{},
			"extensions": map[string]any{appExtension: map[string]any{"mimeTypes": []string{appMIMEType}}},
		},
		"serverInfo": map[string]any{"name": "termiplus", "version": s.version},
	}
}

func (s *Server) listTools() []toolSpec {
	out := make([]toolSpec, 0, len(s.tools))
	for _, t := range s.tools {
		if !modelTool(t.name) {
			continue
		}
		schema, description := t.inputSchema, t.description
		if t.name == "manage_snapshots" {
			schema = `{"type":"object","properties":{"action":{"type":"string","enum":["list","create"]},"workspace":{"type":"string"}},"required":["action","workspace"],"additionalProperties":false}`
			description = "List or create home snapshots. Creation never deletes an older snapshot; use the human console when the limit is reached."
		}
		out = append(out, toolSpec{
			Name:        t.name,
			Description: description,
			InputSchema: json.RawMessage(schema),
			Annotations: toolAnnotations{
				ReadOnlyHint:         t.readOnly,
				DestructiveHint:      t.destructive,
				RequiresConfirmation: t.destructive,
			},
			Meta: toolMeta(t.name),
		})
	}
	return out
}

func (s *Server) callTool(r *http.Request, raw json.RawMessage) (*toolResult, *rpcError) {
	p, err := s.auth.Authenticate(r)
	if err != nil {
		return nil, &rpcError{Code: codeUnauthenticated, Message: "unauthenticated"}
	}
	if s.ids != nil && p.Subject != "" {
		// Fail closed in both cases: never run a tool with a caller-supplied
		// Open WebUI id that conflicts with, or could not be stored as, a
		// binding. A valid token plus a replayed plugin key must not move a
		// home to another identity.
		if err := s.ids.Record(p.Subject, p.UserID); err != nil {
			if errors.Is(err, ErrIdentityConflict) {
				log.Printf("identity: rejected subject %q as Open WebUI user %q: %q", p.Subject, p.UserID, err)
				return nil, &rpcError{Code: codeForbidden, Message: "identity is linked to a different account; contact an administrator"}
			}
			log.Printf("identity: cannot record subject %q: %q", p.Subject, err)
			return nil, &rpcError{Code: codeInternal, Message: "identity store unavailable"}
		}
	}
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
		Meta      map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	// Models write tool arguments, so no argument may carry a control flag:
	// every "_" key (_confirmed, _model, ...) is dropped, and confirmation is
	// taken only from outside the arguments (see wireConfirmed).
	for k := range params.Arguments {
		if strings.HasPrefix(k, "_") {
			delete(params.Arguments, k)
		}
	}
	if wireConfirmed(r, params.Meta) {
		params.Arguments["_confirmed"] = true
	}
	if !modelTool(params.Name) {
		reason := errors.New("this operation is available only in the human management console")
		log.Printf("model tool %q by %q denied: %s", params.Name, p.UserID, reason)
		if t := s.findTool(params.Name); t != nil {
			s.audit(p, t, params.Arguments, "denied", reason)
		}
		return nil, &rpcError{Code: codeForbidden, Message: reason.Error()}
	}
	if params.Name == "manage_snapshots" {
		action := argString(params.Arguments, "action")
		if action != "list" && action != "create" {
			reason := errors.New("the model may only list or create snapshots; use the human console to restore or delete")
			log.Printf("model snapshot action %q by %q denied: %s", action, p.UserID, reason)
			s.audit(p, s.findTool(params.Name), params.Arguments, "denied", reason)
			return nil, &rpcError{Code: codeForbidden, Message: reason.Error()}
		}
		// A caller cannot turn creation into deletion by supplying confirmation.
		delete(params.Arguments, "_confirmed")
		params.Arguments["_model"] = true
	}
	return s.invoke(r.Context(), p, params.Name, params.Arguments)
}

// confirmHeader is set by the Open WebUI plugin, and confirmMetaKey by the
// workspace panel through its MCP Apps host, only after a human said yes.
// Neither is part of the tool arguments a model writes.
const (
	confirmHeader  = "X-Termiplus-Confirmed"
	confirmMetaKey = "io.termiplus/confirmed"
)

// wireConfirmed reports a confirmation sent beside the tool call: exactly one
// confirmHeader with the value "1", or params._meta[confirmMetaKey] == true.
// Any other header value or a repeated header confirms nothing.
func wireConfirmed(r *http.Request, meta map[string]any) bool {
	if v := r.Header.Values(confirmHeader); len(v) == 1 && v[0] == "1" {
		return true
	}
	ok, _ := meta[confirmMetaKey].(bool)
	return ok
}

// modelTool is deliberately an allowlist. New console operations are never
// exposed to models automatically, even for an administrator's chat. The
// list is only an upper bound: with sharing disabled share_desktop is not in
// s.tools at all, which is the real gate.
func modelTool(name string) bool {
	switch name {
	case "list_workspaces", "list_sessions", "request_session", "destroy_session", "reset_workspace", "wipe_home", "manage_snapshots", "share_desktop", appToolName:
		return true
	}
	return false
}

// invoke runs one tool for an authenticated principal through the RBAC,
// entitlement and confirmation gates.
func (s *Server) invoke(ctx context.Context, p Principal, name string, args map[string]any) (*toolResult, *rpcError) {
	t := s.findTool(name)
	if t == nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool " + name}
	}

	needConfirm, gerr := t.gate(p, args)
	if gerr != nil {
		s.audit(p, t, args, "denied", gerr)
		return nil, &rpcError{Code: codeForbidden, Message: gerr.Error()}
	}
	if !argBool(args, "_model") && !needConfirm && t.confirmIf != nil && !confirmed(args) {
		needConfirm = t.confirmIf(ctx, p, args)
	}
	if needConfirm && !confirmed(args) {
		// The OWUI plugin must obtain an explicit human confirmation (a modal)
		// and re-call with the confirmation header; callTool sets _confirmed
		// only from that header or the panel's _meta flag.
		return nil, &rpcError{
			Code:    codeConfirmRequired,
			Message: "human confirmation required",
			Data:    map[string]any{"tool": t.name, "summary": t.description},
		}
	}

	result, herr := t.handle(ctx, p, args)
	if herr != nil {
		s.audit(p, t, args, "error", herr)
		return &toolResult{Content: []contentBlock{{Type: "text", Text: clientError(t.name, p.UserID, herr)}}, IsError: true}, nil
	}
	s.audit(p, t, args, "ok", nil)
	js, err := json.Marshal(result)
	if err != nil {
		return nil, &rpcError{Code: codeInternal, Message: "marshal result"}
	}
	res := &toolResult{Content: []contentBlock{{Type: "text", Text: string(js)}}}
	if t.name == appToolName {
		res.StructuredContent = js
	}
	return res, nil
}

// errBackendUnavailable is what a caller sees when a backing service (the
// gateway, Keycloak) could not be reached. Transport errors from net/http
// carry the internal URL and address ("Get \"http://gateway:8080/...\": dial
// tcp 10.0.0.5:8080: connection refused"); those go to the log only.
const errBackendUnavailable = "backend unavailable, try again later"

// clientError is the text a tool or console caller may see for err. Answers
// from a backend (gateway detail, validation messages) pass through; a
// failure to reach a backend becomes errBackendUnavailable.
func clientError(what, userID string, err error) string {
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) {
		log.Printf("%s by %q: %v", what, userID, err)
		return errBackendUnavailable
	}
	return err.Error()
}

func (s *Server) findTool(name string) *tool {
	for i := range s.tools {
		if s.tools[i].name == name {
			return &s.tools[i]
		}
	}
	return nil
}

func (s *Server) write(w http.ResponseWriter, resp *rpcResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		b = []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"marshal response"}}`)
	}
	writeBody(w, http.StatusOK, b)
}

// writeBody sends a complete JSON body with a Content-Length. Streaming a
// large body leaves it chunked, and a reverse proxy in front (oauth2-proxy)
// was seen to truncate such responses now and then; a known length lets the
// client detect a short body and keeps the proxy from re-framing it.
//
// The headers are flushed on their own, before the body: when both reach
// oauth2-proxy in one TCP write, a kept-alive POST is cut off after its first
// 4 KB about once in 3000 times (0 of 60000 with this split, for any proxy
// version from v7.6 to v7.15.5).
func writeBody(w http.ResponseWriter, status int, b []byte) {
	b = append(b, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_ = http.NewResponseController(w).Flush()
	_, _ = w.Write(b)
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

func confirmed(args map[string]any) bool {
	v, ok := args["_confirmed"].(bool)
	return ok && v
}

func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func argBool(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

func (s *Server) buildTools() []tool {
	return []tool{
		{
			name:        "list_workspaces",
			description: "List the workspaces (profiles) you may launch.",
			inputSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
			readOnly:    true,
			gate:        func(Principal, map[string]any) (bool, error) { return false, nil },
			handle: func(ctx context.Context, p Principal, _ map[string]any) (any, error) {
				all, err := s.backend.ListWorkspaces(ctx, p)
				if err != nil {
					return nil, err
				}
				return s.entitlements().filter(p, all), nil
			},
		},
		{
			name:        "request_session",
			description: "Provision (or attach to) a sandbox session and return its access handle. A persistent session requires the termiplus-persist role and explicit human confirmation.",
			inputSchema: `{"type":"object","properties":{"workspace":{"type":"string"},"persistent":{"type":"boolean","default":false},"label":{"type":"string"}},"required":["workspace"],"additionalProperties":true}`,
			gate: func(p Principal, args map[string]any) (bool, error) {
				if ws := argString(args, "workspace"); !s.entitlements().Allowed(p, ws) {
					return false, fmt.Errorf("you are not entitled to the workspace %q", ws)
				}
				if argBool(args, "persistent") {
					if !p.HasRole(RolePersist) {
						return false, fmt.Errorf("persistent sessions require the %s role", s.roles.persistGroups())
					}
					return true, nil // entitled, but still needs human confirmation
				}
				return false, nil
			},
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				ws := argString(args, "workspace")
				if ws == "" {
					return nil, fmt.Errorf("workspace is required")
				}
				return s.backend.RequestSession(ctx, p, ws, argBool(args, "persistent"), argString(args, "label"))
			},
		},
		{
			name:        "list_sessions",
			description: "List your active sessions.",
			inputSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
			readOnly:    true,
			gate:        func(Principal, map[string]any) (bool, error) { return false, nil },
			handle: func(ctx context.Context, p Principal, _ map[string]any) (any, error) {
				sessions, err := s.backend.ListSessions(ctx, p)
				if err != nil {
					return nil, err
				}
				return s.filterSessions(p, sessions), nil
			},
		},
		{
			name:        "destroy_session",
			description: "Tear down one of your sessions. Destructive: requires explicit human confirmation.",
			inputSchema: `{"type":"object","properties":{"session_id":{"type":"string"}},"required":["session_id"],"additionalProperties":true}`,
			destructive: true,
			gate:        func(Principal, map[string]any) (bool, error) { return true, nil },
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				id := argString(args, "session_id")
				if id == "" {
					return nil, fmt.Errorf("session_id is required")
				}
				name := s.sessionName(ctx, p, id)
				if err := s.backend.DestroySession(ctx, p, id); err != nil {
					return nil, err
				}
				return s.panelResult(ctx, p, "Stopped "+name+".", map[string]any{"destroyed": id})
			},
		},
		{
			name:        "get_network_policy",
			description: "Show the custom DNS entries and internal egress whitelist (admin).",
			inputSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
			readOnly:    true,
			gate:        adminOnly("network policy", false),
			handle: func(ctx context.Context, p Principal, _ map[string]any) (any, error) {
				return s.backend.GetNetworkPolicy(ctx, p)
			},
		},
		{
			name:        "get_entitlements",
			description: "Show which groups may use which workspace (admin).",
			inputSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
			readOnly:    true,
			gate:        adminOnly("entitlements", false),
			handle: func(context.Context, Principal, map[string]any) (any, error) {
				e := s.entitlements()
				return map[string]any{"entitlements": json.RawMessage(e.marshal()), "editable": s.entPath != ""}, nil
			},
		},
		{
			name:        "set_entitlements",
			description: "Replace which groups may use which workspace (admin). Security-sensitive: requires the termiplus-admin role and explicit human confirmation.",
			inputSchema: `{"type":"object","properties":{"entitlements":{"type":"object"}},"required":["entitlements"],"additionalProperties":true}`,
			destructive: true,
			gate:        adminOnly("entitlements", true),
			handle: func(_ context.Context, _ Principal, args map[string]any) (any, error) {
				raw, err := json.Marshal(args["entitlements"])
				if err != nil {
					return nil, err
				}
				e, err := s.setEntitlements(raw)
				if err != nil {
					return nil, err
				}
				return map[string]any{"entitlements": json.RawMessage(e.marshal())}, nil
			},
		},
		{
			name:        "set_network_policy",
			description: "Set custom DNS entries and internal egress whitelist (admin). Security-sensitive: requires the termiplus-admin role and explicit human confirmation.",
			inputSchema: `{"type":"object","properties":{"policy":{"type":"object"}},"required":["policy"],"additionalProperties":true}`,
			destructive: true,
			gate:        adminOnly("network policy", true),
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				pol, err := json.Marshal(args["policy"])
				if err != nil {
					return nil, err
				}
				if err := s.backend.SetNetworkPolicy(ctx, p, pol); err != nil {
					return nil, err
				}
				return map[string]any{"applied": true}, nil
			},
		},
		{
			name:        "manage_group",
			description: "List the termiplus groups (action \"list\") or the members of one (action \"members\", group) (admin).",
			inputSchema: `{"type":"object","properties":{"action":{"type":"string","enum":["list","members"]},"group":{"type":"string"}},"required":["action"],"additionalProperties":false}`,
			readOnly:    true,
			gate:        adminOnly("user management", false),
			handle: func(ctx context.Context, _ Principal, args map[string]any) (any, error) {
				return s.manageGroup(ctx, args)
			},
		},
		{
			name:        "manage_user",
			description: "Show a user's termiplus groups (action \"show\", username) or add/remove them to/from one (actions \"add_to_group\" / \"remove_from_group\", username, group) (admin). Changes are security-sensitive: they require the termiplus-admin role and explicit human confirmation. Users themselves are created in the identity provider.",
			inputSchema: `{"type":"object","properties":{"action":{"type":"string","enum":["show","add_to_group","remove_from_group"]},"username":{"type":"string"},"group":{"type":"string"}},"required":["action","username"],"additionalProperties":true}`,
			destructive: true,
			gate:        manageUserGate,
			handle: func(ctx context.Context, p Principal, args map[string]any) (any, error) {
				return s.manageUser(ctx, p, args)
			},
		},
		{
			name:        "get_audit_log",
			description: "Show the newest recorded state-changing calls (sessions, entitlements, network policy, group changes): who, what, when and the outcome, newest first (admin). Optional filters: actor (user id), tool, since (RFC 3339 time), limit (1-500, default 50).",
			inputSchema: `{"type":"object","properties":{"actor":{"type":"string"},"tool":{"type":"string"},"since":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":500}},"additionalProperties":false}`,
			readOnly:    true,
			gate:        adminOnly("the audit log", false),
			handle: func(_ context.Context, _ Principal, args map[string]any) (any, error) {
				return s.getAuditLog(args)
			},
		},
	}
}

// adminOnly gates a tool on the admin role; confirm marks it as needing an
// explicit human confirmation.
func adminOnly(what string, confirm bool) func(Principal, map[string]any) (bool, error) {
	return func(p Principal, _ map[string]any) (bool, error) {
		if !p.HasRole(RoleAdmin) {
			return false, fmt.Errorf("%s requires the %s role", what, RoleAdmin)
		}
		return confirm, nil
	}
}
