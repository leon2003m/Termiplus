# termiplus system map

A walkable map of this repo for agents who will change it. The source tree is
the truth; every card cites `path:line` and stops there. Edit this file only:
`AGENTS.md` and `routing.md` next to it are generated twins (`make map`), and
`make lint` fails if they drift.

Baseline verified against commit `a35e601` on 2026-10-19; native integration
updates reflect the working tree on 2026-11-05. Individual cards retain their
verification dates. Lines may move; cited symbols are the stable anchor.

## Where to go

| Question | Open |
|---|---|
| How do I walk this map, what are live / leftover / ghost? | [CONTEXT.md](CONTEXT.md) |
| What is X (a noun)? | [objects/_index.md](objects/_index.md), then one card |
| How does X move (request, create, tool call, stream, departure, release)? | [processes/](processes/) |
| I am changing X, what else moves? | [effects/CONTEXT.md](effects/CONTEXT.md) |
| Which node types and fields are allowed? | [_meta/schema.md](_meta/schema.md) |
| Adding a card | copy [_templates/object.md](_templates/object.md) or [_templates/process.md](_templates/process.md) |
| Rules for commits, security boundaries, releases | [../AGENTS.md](../AGENTS.md) (not this map) |

## The system in five lines

1. **gateway** (`cmd/gateway`, `internal/gateway`) is what Open WebUI talks to as a terminal: `/p/<policy>/...` with the gateway API key. It starts one container per user and policy (or per chat) and proxies to it.
2. **sockproxy** (`cmd/sockproxy`, `internal/sockproxy`) is the only holder of the Docker socket. It allows a handful of endpoints and rebuilds every create request. The gateway never reaches Docker directly.
3. **mcp** (`cmd/mcp`, `internal/mcp`) is the alpha control plane: limited MCP lifecycle/storage tools for chat, and a human management console. It calls the gateway's `/control/v1/` API; it never touches Docker.
4. **netpolicy** (`internal/netpolicy`) plus `deploy/firewall.sh` and `deploy/dns-forwarder` decide what a terminal may reach. Public egress is allowed, internal is denied except admin-set entries.
5. **deploy/** is compose files (base plus overlays), host firewall and systemd units. **image/** is the terminal and desktop images. Image digests, pinned CI tools and the Go toolchain are kept current by weekly Updatecli pull requests (`updatecli.d/`, `.forgejo/workflows/updatecli.yml`), not by hand. Python packages in both images are hash-locked (`image/requirements-open-terminal.lock`, `image/desktop/requirements-workspace.lock`; regenerate with `make lock-python-shipped`). Admins add or pin workspace packages in the untracked `deploy/workspace-packages.in`; `make lock-python` writes `deploy/workspace-packages.lock`, and `image/build-desktop.sh` feeds it to `image/desktop/Dockerfile` (docs/workspace-packages.md). `OPEN_TERMINAL_VERSION` in `image/Dockerfile` is the one source of the Open Terminal version, and `make lint` checks the lock against it. Upstream Open WebUI and Open Terminal releases are bumped nightly by `scripts/nightly.sh` (see [nightly-update](processes/nightly-update.md)). `TERMIPLUS_VERSION` has no default in the compose files.

## Names that collide (read before any card)

| Word you see | What it is in code | Card |
|---|---|---|
| **workspace** (MCP tools, plugin, console) | a gateway **Policy** name from `policies.json` | [Policy](objects/workspaces/policy.md) |
| **session** (MCP, `session_id`) | a terminal **container** name, `ot-u-…` (persistent) or `ot-e-…` (ephemeral) | [Terminal container](objects/workspaces/terminal-container.md) |
| **session** (`X-Session-Id` from Open WebUI) | the **chat** id; picks the ephemeral container, ignored for persistent | [Terminal container](objects/workspaces/terminal-container.md) |
| **home** | a Docker volume `ot-home-…` mounted at `/home/user`; one per user and `Policy.home` group | [Home volume](objects/workspaces/home-volume.md) |
| **archive helper** | a never-started container `ot-a-…` that mounts one home so the gateway can tar it | [Archive helper](objects/workspaces/archive-helper.md) |
| **archive** (departed user) | a stored tar of a home under `BACKUP_DIR/archived/`, not the helper | [Backup](objects/storage/backup.md) |
| **user id** | the **Open WebUI user id** (`X-User-Id`), the key for every name hash | [Principal](objects/identity/principal.md) |
| **subject** | the **OIDC subject** from Keycloak, mapped once to an Open WebUI id | [IdentityStore](objects/identity/identity-store.md) |
| **persist**, `termiplus-persist` | an MCP role (Keycloak group) needed to *request* a persistent session; which workspaces a user sees is Entitlements | [Principal](objects/identity/principal.md) |
| **policy** (sandbox network) | `netpolicy.Policy`: DNS entries and egress allows, not a terminal Policy | [Network policy](objects/sandbox/network-policy.md) |
| **key** | nine different secrets (gateway, control, admin, proxy token, key secret, plugin key, Keycloak client secret, MQTT password, dev token); never interchangeable | [Service keys](objects/identity/service-keys.md) |

## Sandbox source identity (2026-11-05)

`deploy/firewall.sh` binds every resolved container on both sandbox bridges to
its host port, Docker MAC and IPv4/ARP sender address before bridge learning.
Unresolved ports drop. Alternating detached source chains keep enforcement
attached throughout refreshes; existing static MAC port locks remain in place.
Port discovery matches host `link-netnsid` to `lsns NETNSID` for Docker's PID;
it does not inspect workspace-controlled links. `--watch-ports` refreshes on link
events, including recreated service pins, and the timer reconciles state.
Policy changes activate a separate repeatable firewall reload service. Complete
IPv4/IPv6 policies commit in separate restore transactions, with chain and policy
hashes detecting incomplete or stale state. Static denies do not require a
gateway; the DNS forwarder can only use validated upstream DNS. Each run reuses
one bridge discovery snapshot for pins, rules and its marker; legacy service pin
contents are hashed. Compose reserves low service addresses using upper-half
`ip_range` pools, and forwarder privileges require a trusted service label rather
than address ownership alone. See the
[firewall card](objects/sandbox/firewall-chain.md),
[host update](../docs/deploy-alpha.md#host-source-identity-update) and
[isolated kernel regression](../test/integration/source-pins.py). The gateway
HTTP protocol is unchanged; a bearer key does not authenticate its peer.

Home exports admit one running or queued operation per user. With
`EXPORT_MAX_BYTES` configured, `copyHomeArchive` in `internal/gateway/homes.go`
checks raw tar bytes and cumulative logical member sizes, refusing oversized
sparse members before consuming their body. See [archive helper](objects/workspaces/archive-helper.md)
and [backup](objects/storage/backup.md).

## Native workspace integration (2026-11-04)

Open WebUI 0.14.3 + Open Terminal 0.19.4 own interactive Desktop, Browser, Git,
files, terminals and events (app previews open in the Browser tab). Termiplus owns container isolation,
user/policy/chat routing, homes, backups, entitlements and human administration.
See [native Desktop](processes/desktop-stream.md),
[native app preview](processes/port-forward.md),
[model tool boundary](objects/control-plane/mcp-tools.md) and
[migration](../docs/native-integration.md). No AI administration or snapshot
pruning is exposed. Console previews have socket deadlines. The gateway admits
eight image responses, four per user. Workspace fetches have a separate
three-second deadline. Only decoding/encoding holds the image slot; workspace
waits and cache hits do not. Image writes get two to four seconds.
The native image smoke test runs under Sysbox, including Chromium with its
sandbox enabled. The desktop CI job installs a checksum-pinned Sysbox package;
ordinary Docker is insufficient for that browser sandbox test on the live host.

The shipped workspace choices are Desktop (`default`) and Temporary desktop
(`scratch`), both Sysbox with native Desktop/Browser enabled. The complete
`image/desktop` includes Dolphin, Chromium, Kate, dark theme and wallpaper;
`image/` remains its build dependency. See the [image comparison](../docs/open-terminal-image-review.md).
It also supplies standard workspace CLI/document tools, scientific Python and
Jupyter, plus a private Sysbox Docker daemon with Compose/Buildx. The API venv
stays separate from user Python; native model context announces the shared graphical
desktop and explains desktop input. `image/desktop/defaults.py` migrates obsolete
app launchers and removes session-ending UI controls without resetting the layout.
It explicitly suppresses inherited logout/lock/mail shortcuts in partial saved
profiles, and preserves malformed INI/XML files as `.invalid-*` backups before
seeding usable defaults.

`image/desktop/files/usr/local/bin/xdotool` bounds native pointer synchronization
so repeated clicks at the current position do not hang, and turns libxdo's
unknown-key warnings into failed native actions with partial-batch progress.
Native schema guidance
uses the pixel size of the desktop: the policy's `desktop_size`, or the user's
choice where the policy has `desktop_size_choice`; smoke tests verify that contract.

`.github/scripts/native-tool-contract.py` resolves Open WebUI's actual machine
callables (`get_machine_tools`; terminal servers are called Machines since 0.13.5) and deterministically tests every published model tool, parameter and
Desktop/Browser action against a disposable scratch chat. Its independent DOM
oracle is `.github/scripts/native-tool-fixture.py`; results and scope are in
[tool validation](../docs/native-tool-validation.md). Inventory drift fails coverage;
live callable descriptions must retain the gateway's pixel-coordinate guidance.
`test/native-independent/` preserves a fresh DeepSeek session's separately
authored and executed native HTTP/PTY proof, with its scope and remaining visual
limits distinguished from the actual Open WebUI callable suite.

[Supported tools and adaptations](../docs/tool-support.md) is the explicit
18-native/7-plugin inventory and integration boundary: no core Open WebUI fork,
but intentional OpenAPI description rewriting and image command/default wrappers.
The [frontend acceptance](../docs/reviews/2026-11-05-frontend-acceptance.md)
records real viewer rendering, model-to-viewer delivery, download and native
Desktop/Chrome UI checks in a disposable normal-user chat.

The release workflow publishes a Trivy-generated SPDX package SBOM for the
complete desktop as a signed, verified cosign attestation after image export.
This avoids BuildKit's 80 MiB inline file-level SBOM limit while retaining image
signatures and maximum provenance. Other images keep their inline BuildKit SBOMs;
all six have downloadable package SBOMs and scan reports. See [release](processes/release.md).
