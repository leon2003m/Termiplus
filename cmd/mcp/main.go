// Command mcp runs the termiplus control-plane MCP server (see docs/mcp.md).
//
// Sessions are provisioned through the gateway's /control/v1 API. Callers are
// authenticated by an OIDC proxy (oauth2-proxy) in front of the server
// (MCP_AUTH=proxy); termiplus never verifies tokens itself. MCP_AUTH=dev selects
// a static bearer token for local development.
package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"termiplus/internal/config"
	"termiplus/internal/mcp"
)

var version = "dev"

func main() {
	config.HealthcheckIfRequested(config.Get("LISTEN_ADDR", ":8090"), "/healthz")

	addr := config.Get("LISTEN_ADDR", ":8090")
	gatewayURL := config.Get("GATEWAY_URL", "http://gateway:8080")
	publicURL := config.Get("GATEWAY_PUBLIC_URL", gatewayURL)

	// The real backend drives the gateway's /control/v1 API with CONTROL_API_KEY.
	// The in-memory stub is only for local development and must be asked for.
	var backend mcp.Backend
	stubMode := false
	switch controlKey := config.Secret("CONTROL_API_KEY", false); {
	case config.Get("MCP_STUB_BACKEND", "") == "1":
		// Asked for explicitly; wins over CONTROL_API_KEY so that tests can
		// combine it with the screen-share viewer, which needs the key.
		log.Print("WARNING: using the in-memory stub backend (MCP_STUB_BACKEND=1); no real sessions are created")
		backend = mcp.NewStubDevBackend(publicURL)
		stubMode = true
	case controlKey != "":
		backend = mcp.NewGatewayBackend(gatewayURL, publicURL, controlKey, config.Secret("ADMIN_API_KEY", false))
	default:
		log.Fatal("CONTROL_API_KEY is required (or MCP_STUB_BACKEND=1 for local development)")
	}

	// Which groups grant the persist and admin roles. Unset: the groups
	// termiplus-persist / termiplus-admin, matched exactly as forwarded.
	var roles *mcp.RoleMap
	if p, a := splitRoles(config.Get("MCP_PERSIST_ROLES", "")), splitRoles(config.Get("MCP_ADMIN_ROLES", "")); len(p)+len(a) > 0 {
		var err error
		if roles, err = mcp.NewRoleMap(p, a); err != nil {
			log.Fatal(err)
		}
	}

	var auth mcp.Authenticator
	authDesc := ""
	switch mode := config.Get("MCP_AUTH", ""); mode {
	case "proxy":
		if config.Secret("MCP_DEV_TOKEN", false) != "" {
			log.Fatal("MCP_DEV_TOKEN must not be set with MCP_AUTH=proxy")
		}
		// With MCP_OWUI_PLUGIN_KEY, sessions belong to the Open WebUI user the
		// plugin names (same homes as that user's Open WebUI terminals).
		owuiKey := config.Secret("MCP_OWUI_PLUGIN_KEY", false)
		if owuiKey == "" {
			log.Fatal("MCP_OWUI_PLUGIN_KEY is required with MCP_AUTH=proxy; the MCP listener is reachable from the gateway network and must authenticate Open WebUI identity claims")
		}
		if len(owuiKey) < 32 {
			log.Fatal("MCP_OWUI_PLUGIN_KEY must be at least 32 characters")
		}
		auth, authDesc = mcp.ProxyHeaderAuthenticator{OWUIKey: owuiKey, Roles: roles}, "identity from the OIDC proxy, sessions keyed by the OIDC subject"
		if owuiKey != "" {
			authDesc = "identity from the OIDC proxy, sessions keyed by the Open WebUI user id"
		}
	case "dev":
		tok := config.Secret("MCP_DEV_TOKEN", true)
		log.Print("WARNING: MCP_AUTH=dev - every caller with MCP_DEV_TOKEN acts as MCP_DEV_USER; never use this in production")
		auth = mcp.NewStaticAuthenticator(map[string]mcp.Principal{
			tok: {UserID: config.Get("MCP_DEV_USER", "dev"), Roles: splitRoles(config.Get("MCP_DEV_ROLES", ""))},
		})
		authDesc = "DEV static token"
	default:
		log.Fatalf("MCP_AUTH must be \"proxy\" (behind oauth2-proxy) or \"dev\", got %q", mode)
	}

	srv := mcp.NewServer(auth, backend, version).WithRoles(roles)
	log.Printf("roles: %s", roles)
	// Kill-switch: with MCP_SHARES=off (or a -tags noshare build) the share
	// tool, store, console routes and stream listener are never wired up. A
	// security switch must not fail open on a typo: every common "off" spelling
	// disables, and an unrecognized value warns loudly instead of silently
	// staying enabled. Empty/unset keeps the default (enabled).
	switch v := strings.ToLower(strings.TrimSpace(config.Get("MCP_SHARES", ""))); v {
	case "off", "false", "0", "no", "disable", "disabled":
		srv.DisableSharing()
	case "", "on", "true", "1", "yes", "enable", "enabled":
		// default and explicit enable: sharing stays on
	default:
		log.Printf("WARNING: MCP_SHARES=%q is not recognized; sharing remains ENABLED (set MCP_SHARES=off to disable)", v)
	}
	// The factory reset needs ALLOW_HOME_REMOVE=1 on the socket proxy; the same
	// variable (passed through compose) hides the panel action when it is off.
	srv.WithHomeRemove(config.Get("ALLOW_HOME_REMOVE", "") == "1")
	sharing := srv.SharingEnabled()
	if !sharing {
		log.Print("screen sharing disabled (MCP_SHARES=off)")
	}
	entDesc := "all workspaces open to every signed-in user (no MCP_ENTITLEMENTS_FILE)"
	if f := config.Get("MCP_ENTITLEMENTS_FILE", ""); f != "" {
		if _, err := srv.WithEntitlementsFile(f); err != nil {
			log.Fatalf("MCP_ENTITLEMENTS_FILE: %v", err)
		}
		entDesc = "entitlements from " + f + " (admins can change them)"
	} else if config.Get("MCP_AUTH", "") == "proxy" {
		log.Fatal("MCP_ENTITLEMENTS_FILE is required with MCP_AUTH=proxy; use an explicit least-privilege workspace policy")
	}

	// manage_user / manage_group: group membership in Keycloak, through the
	// admin API as a service account. Off unless MCP_KC_ADMIN_URL is set.
	if kc := config.Get("MCP_KC_ADMIN_URL", ""); kc != "" {
		dir, err := mcp.NewKeycloakDirectory(kc, config.Get("MCP_KC_REALM", "termiplus"),
			config.Get("MCP_KC_CLIENT_ID", "termiplus-mcp-admin"), config.Secret("MCP_KC_CLIENT_SECRET", true))
		if err != nil {
			log.Fatalf("MCP_KC_ADMIN_URL: %v", err)
		}
		srv.WithDirectory(dir, config.Get("MCP_KC_GROUP_PREFIX", "termiplus-"))
		entDesc += ", user management via " + kc
	}

	// Every state-changing tool call (chat and console) is recorded here and
	// admins read it with get_audit_log.
	if f := config.Get("MCP_AUDIT_FILE", ""); f != "" {
		a, err := mcp.OpenAuditLog(f, config.IntIn("MCP_AUDIT_MAX_MB", 5, 0, 1<<20)<<20)
		if err != nil {
			log.Fatal(err)
		}
		srv.WithAuditLog(a)
		entDesc += ", audit log " + f
	}

	// Console links (downloads, "start this desktop") use the console's origin;
	// desktop and share links use the desktops' own origin. They must differ:
	// desktop content is user-controlled and must not run on the console's
	// origin.
	consoleURL := config.Get("CONSOLE_PUBLIC_URL", "")
	desktopURL := config.Get("STREAM_PUBLIC_URL", "")
	if consoleURL != "" && desktopURL != "" && sameOrigin(consoleURL, desktopURL) {
		log.Fatal("STREAM_PUBLIC_URL (desktops) must be a different origin from CONSOLE_PUBLIC_URL (console)")
	}
	srv.WithUIBase(consoleURL).WithDesktopBase(desktopURL)
	if stubMode {
		// In-memory shares, snapshots and links so every panel control works.
		if err := mcp.ConfigureStubServer(srv); err != nil {
			log.Fatal(err)
		}
	}

	// Which Open WebUI user each OIDC subject belongs to, learned from plugin
	// calls; the management UI needs it.
	var ids *mcp.IdentityStore
	if f := config.Get("MCP_IDENTITY_FILE", ""); f != "" {
		var err error
		if ids, err = mcp.OpenIdentityStore(f); err != nil {
			log.Fatal(err)
		}
		srv.WithIdentities(ids)
	} else if config.Get("MCP_AUTH", "") == "proxy" && config.Secret("MCP_OWUI_PLUGIN_KEY", false) != "" {
		// Without the store the plugin could name any Open WebUI user on every
		// call; the immutable subject binding is what stops that.
		log.Fatal("MCP_OWUI_PLUGIN_KEY needs MCP_IDENTITY_FILE")
	}

	// Departed users: archive the homes of users disabled or deleted in
	// Keycloak after MCP_DEPARTED_AFTER (off unless set).
	if after := config.Duration("MCP_DEPARTED_AFTER", 0); after > 0 {
		if config.Get("MCP_KC_ADMIN_URL", "") == "" || ids == nil {
			log.Fatal("MCP_DEPARTED_AFTER needs user management (MCP_KC_ADMIN_URL) and MCP_IDENTITY_FILE")
		}
		store, err := mcp.OpenDepartedStore(config.Get("MCP_DEPARTED_FILE", "/data/departed.json"))
		if err != nil {
			log.Fatal(err)
		}
		srv.WithDeparted(store, after)
		go srv.RunDeparted(context.Background(), config.Duration("MCP_DEPARTED_INTERVAL", 6*time.Hour))
		entDesc += ", departed users archived after " + after.String()
	}

	// The management UI trusts the sign-in proxy's identity headers, so it
	// only runs behind it (MCP_AUTH=proxy) on its own listener.
	if uiAddr := config.Get("UI_LISTEN_ADDR", ""); uiAddr != "" {
		if config.Get("MCP_AUTH", "") != "proxy" || ids == nil {
			log.Fatal("UI_LISTEN_ADDR needs MCP_AUTH=proxy and MCP_IDENTITY_FILE")
		}
		if consoleURL == "" {
			// Console writes are only accepted from this origin; behind a TLS
			// proxy the request itself cannot tell it.
			log.Fatal("UI_LISTEN_ADDR needs CONSOLE_PUBLIC_URL (the console's https:// origin)")
		}
		if sharing {
			// View-only desktop share links (share_desktop).
			shares, err := mcp.OpenShareStore(config.Get("MCP_SHARES_FILE", ""))
			if err != nil {
				log.Fatal(err)
			}
			srv.WithShares(shares)
		}
		// Only desk-auth may set the identity headers this listener trusts.
		peer := config.Get("UI_TRUSTED_PEER", "desk-auth")
		ui := &http.Server{Addr: uiAddr, Handler: mcp.OnlyFrom(peer, mcp.NewUI(srv, ids)), ReadHeaderTimeout: 10 * time.Second}
		go func() { log.Fatal(ui.ListenAndServe()) }()
		log.Printf("management UI listening on %s, only for %s", uiAddr, peer)
	}

	// Image-only screen shares: own listener, own origin, own sign-in proxy
	// (desk-stream-auth), never the console's.
	// With MCP_SHARES=off the handler and listener are never constructed.
	if streamAddr := config.Get("STREAM_LISTEN_ADDR", ""); streamAddr != "" && !sharing {
		log.Print("WARNING: STREAM_LISTEN_ADDR is ignored because MCP_SHARES=off")
	} else if streamAddr != "" {
		controlKey := config.Secret("CONTROL_API_KEY", false)
		if config.Get("MCP_AUTH", "") != "proxy" || ids == nil || controlKey == "" {
			log.Fatal("STREAM_LISTEN_ADDR needs MCP_AUTH=proxy, MCP_IDENTITY_FILE and CONTROL_API_KEY")
		}
		if consoleURL == "" || desktopURL == "" {
			log.Fatal("STREAM_LISTEN_ADDR needs CONSOLE_PUBLIC_URL and STREAM_PUBLIC_URL (two different origins)")
		}
		h, err := mcp.NewDesktopHandler(srv, ids, gatewayURL, controlKey)
		if err != nil {
			log.Fatal(err)
		}
		// Only desk-stream-auth may set the identity headers this listener trusts.
		peer := config.Get("STREAM_TRUSTED_PEER", "desk-stream-auth")
		ds := &http.Server{Addr: streamAddr, Handler: mcp.OnlyFrom(peer, h), ReadHeaderTimeout: 10 * time.Second}
		go func() { log.Fatal(ds.ListenAndServe()) }()
		log.Printf("screen shares listening on %s, only for %s", streamAddr, peer)
	}

	log.Printf("termiplus mcp %s listening on %s, gateway %s, auth: %s, %s", version, addr, gatewayURL, authDesc, entDesc)
	s := &http.Server{Addr: addr, Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(s.ListenAndServe())
}

func splitRoles(s string) []string {
	var out []string
	for _, r := range strings.Split(s, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// sameOrigin reports whether two URLs share scheme, host and port (a missing
// port is the scheme's default). Unparsable URLs count as the same, so a
// typo cannot slip past the check.
func sameOrigin(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return true
	}
	origin := func(u *url.URL) string {
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
		}
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) + ":" + port
	}
	return origin(ua) == origin(ub)
}
