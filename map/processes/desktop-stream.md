---
type: process
status: verified
verified: 2026-11-04 (native integration)
consumes: [../objects/identity/principal.md, ../objects/identity/identity-store.md]
produces: []
---

# Native Desktop

The owner uses Open WebUI's native Desktop tab and tools on the selected
terminal connection. HTTP `/desktop/*` uses the gateway bearer and user/chat
headers; Desktop stream/audio use first-frame authentication. The gateway
substitutes the derived container key and relays frames. Browser capability
WebSockets instead authenticate with the gateway bearer in the upgrade headers,
on the three narrowly matched native view endpoints. Other sockets retain
first-frame auth. Source: `internal/gateway/ws.go:serveWebSocket`,
`internal/gateway/gateway.go:ServeHTTP`, `internal/gateway/native_test.go`.

The image uses Open Terminal 0.19.4, XFCE and TigerVNC's Unix socket. No second
Kasm server, VNC password, owner stream listener, player or port 6901 exists.
Source: `image/Dockerfile`, `image/desktop/Dockerfile`.

Console previews use the native `POST /desktop/manage` screenshot method with
`X-User-Id` (`internal/gateway/preview.go:capturePreview`). A workspace that
still runs an Open Terminal 0.18.9 image answers that route with 404 or 405. Only
for these two statuses, the gateway reads `GET /desktop/screenshot` with the same
headers, deadline and size limit
(`preview_test.go:TestDesktopPreviewFallsBackForOlderWorkspace`). The previews use
320-pixel normalization and a 30-second cache. A frame captured in the first
2 minutes after a start stays valid for 3 seconds only
(`internal/gateway/preview.go:previewTTL`). The frame time is taken before the
fetch; Docker's start time applies when it is newer (a restart outside the
gateway) and is stored for control status. A frame of a desktop younger than 2 minutes that is
(almost) all black has not been painted yet: it is not cached, and the gateway
answers 503 with `X-Preview-State: starting` and `Retry-After`
(`internal/preview/image.go:IsBlank`). The console proxy passes this answer on.
The console then shows "Starting…" and asks again on the next refresh. An older
desktop with a black screen is returned as an image. The console forwards the gateway's `max-age`, and `max-age=0` for an
unknown form. They do not start a stopped container. `internal/preview/image.go` rejects invalid/oversized images
and re-encodes pixels. The request deadline is five seconds. Workspace
headers/body fetches have an independent three-second deadline. Normalized
image writes get two to four seconds and cover the final HTTP flush.
`internal/preview/response.go` provides socket cancellation and per-service
admission: eight gateway responses (four per user) and one decoder/encoder. Workspace fetches, cache hits
and preview mutex waits never hold that image slot. Admitted decoder waiters
are bounded by the response limit and context. Excess responses return 429.
Fetch/decoder timeouts select 504; write-start failures select 503, never an
implicit empty 200. Cancelled sockets may prevent delivery of that status.

Changes affect the desktop overlay, image smoke tests, gateway preview tests
and OIDC fixtures. They must preserve tenant routing. Native image tests and real Open WebUI testing are separate gates.

The image also packages the Termiplus applications and theme: Dolphin, Chromium,
Kate and wallpaper. `image/desktop/files/usr/local/bin/startxfce4` is invoked
by Open Terminal inside its display/D-Bus session; it seeds missing preferences
and sets the wallpaper for the connected monitor only if its current image is
absent. `image/desktop/defaults.py` seeds the dock before XFCE creates stock
panels, migrates removed Firefox/Ristretto/htop and mail launchers on saved homes,
sets Chromium and Dolphin as defaults, removes panel actions and disables
logout/lock/mail keyboard shortcuts, including inherited bindings absent from
partial saved profiles. Malformed MIME/panel/shortcut files are preserved as
`.invalid-*` backups and replaced with valid defaults so startup can recover.
Hidden desktop entries omit unsupported
mail, TeX documentation GUI and logout; XFCE kiosk settings disable shutdown
and saved sessions. These are UI guards, not a restriction against the user
with sudo. Other personal settings remain on the existing home volume. The native smoke
test checks the running XFCE wallpaper selection and Dolphin folder association.

`image/desktop/prepare.py` acquires native Chromium profile leases before
removing abandoned singleton symlinks after container recreation. Managed homes
survive but PIDs are reused; active leases and unmanaged profiles stay intact.
The desktop Dockerfile's `OPEN_TERMINAL_INFO` adds coordinate rules through
the upstream `/system` prompt. Click/move require `x/y`; `to_x/to_y` are drag
destinations. Open WebUI model vision capability must be enabled for image tools.
`internal/gateway/native_schema.go` adds these requirements to native OpenAPI
operation and field descriptions as well; runtime action validation is unchanged.
The screen size is the policy's `desktop_size` (the shipped policies use
1920x1080; without the field it is 1280x800, the image's fallback,
`internal/gateway/desktop_size.go`; width and height must be even). The gateway passes it as
`OPEN_TERMINAL_DESKTOP_SIZE`; `image/desktop/patch_desktop_size.py` patches Open
Terminal at image build to read it (fallback 1280x800). Native schema
descriptions name that size and explain raw pixels and conversion from
normalized vision coordinates; `specPolicies` does not share a schema across
sizes. Where the policy has `desktop_size_choice`, a user's choice replaces its size
(see [Policy](../objects/workspaces/policy.md)). The schema then names no size
(`proxyHTTP`, `anySize`), and `describeDesktopScreen` adds the user's size to
`GET /system`. The size is part of the config hash, so a changed one recreates the
container on its next use. `internal/preview/image.go` accepts screens up to
2560x1600. The smoke test checks the size.
`image/desktop/files/usr/local/bin/xdotool` intercepts only the two native
synchronous pointer-move command shapes, then checks actual pointer position
with a deadline. This avoids TigerVNC waits on repeated clicks at the current
position, including drag starts. It also turns unknown-key warnings from the
native `key --clearmodifiers` command into a nonzero exit, preserving native
partial-batch failure reporting. Other xdotool commands pass through unchanged.
The smoke test repeats native clicks at the same point to catch input timeouts.
User Python and the explicitly installed notebook kernel use `/opt/workspace`;
the API retains `/opt/open-terminal`. Inner Docker starts through `image/start`
under Sysbox, using its own socket, and Tini is PID 1.

Live model-tool contract verification uses `.github/scripts/native-tool-contract.py`
and `.github/scripts/native-tool-fixture.py` to observe actual DOM input from
shared Desktop Chromium and native Browser. It covers all published actions,
repeated clicks, batch preflight and Desktop/Browser partial failures through the actual
Open WebUI callables. It also asserts the live published coordinate descriptions;
this is separate from model inference.

Kate joins Dolphin in missing-only per-user palette seeding from /etc/xdg
(`image/desktop/files/usr/local/bin/startxfce4` and `files/etc/xdg/katerc`);
existing personal settings still win. UiSettings ColorScheme=* follows the Qt
platform palette.
