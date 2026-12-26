# Security policy

termiplus runs untrusted, AI-generated code for many users. The maintainers take security reports seriously.

## Terms

| Term | Meaning |
|---|---|
| terminal container | The Docker container in which a user's code runs |
| workspace | The environment in which a user works. A policy defines it, and a terminal container runs it |
| gateway | The termiplus service that authenticates requests and starts terminal containers |
| MCP server | The termiplus service that gives AI models and the console a tool interface to the gateway |
| console | The web page where people manage workspaces, backups and access |
| socket proxy | The termiplus service that is the only holder of the Docker socket. It allows only the requests on its allowlist |
| host firewall | The firewall that `deploy/firewall.sh` installs on the host |
| `ot-sandbox`, `ot-offline` | The two Docker bridge networks to which terminal containers connect |
| bridge port | The port of the host bridge to which one container connects |
| MAC address | The hardware address of a network interface |
| source pin | A host firewall rule that ties one container to its bridge port, MAC address and IPv4 address. Other text calls it a binding |
| source guard | A bridge firewall chain that drops every packet that does not match a source pin |
| ARP | The protocol that finds the MAC address of an IPv4 address. The ARP sender is the sender that an ARP message names |
| EtherType | The field of an Ethernet frame that names its protocol |
| bridge learning | The bridge records which MAC address is behind which port |
| neighbour entry | An entry in the ARP table of a system. It maps an IPv4 address to a MAC address |
| poisoned entry | A neighbour entry that an attacker made false, so that requests go to the wrong container |
| network namespace ID | The number that Linux gives to the private network stack of a container |
| port watcher | The host service `termiplus-portlock.service`. It pins each new port |
| firewall timer | The host timer `termiplus-firewall-watch.timer`. It checks the host firewall every 20 seconds |
| peer | The system at the other end of a network connection |
| origin | The scheme, host name and port of a web address. A browser keeps pages of different origins apart |
| Open WebUI | The chat web application that sends user requests to the gateway |
| trusted terminal relay | The path in Open WebUI that forwards terminal requests to the gateway with the gateway key |
| egress proxy | A proxy through which traffic leaves a terminal container for the outside network |

## Reporting a vulnerability

Do not open a public issue for security problems.

1. Report the problem privately through GitHub. Use **Security → Report a vulnerability** on this repository.
2. If that function is not available, contact the maintainer @leon2003m directly on GitHub.

Include this information in your report:

- What an attacker can do. Examples: escape a terminal container, reach another user's container, reach the Docker socket, reach internal networks.
- The steps to reproduce the problem, with the configuration that you used (runtime, policy, versions).
- Any proof-of-concept.

The maintainers acknowledge your report within 7 days. They release fixes for confirmed issues as soon as possible. They credit you, unless you prefer not to be credited.

## Supported versions

| Version | Supported |
|---|---|
| latest 1.x release | yes |
| release candidates (`-rc.N`) | until the final release of that version |
| older releases | no, update to a newer release |
| `dev` branch | best effort |

## In scope

These problems are in scope:

- Escaping a terminal container, or bypassing the gVisor/Sysbox isolation that termiplus configures.
- Reaching another user's container, files or sessions.
- Using the socket proxy to do anything outside its allowlist.
- Bypassing gateway authentication, or impersonating another user.
- Bypassing the MCP server's sign-in, roles, entitlements or confirmations.
- Acting as another user through the console or native workspaces.
- Script that runs in a desktop or a native app preview and acts on the origin of the console.
- Reaching private networks or the host from a terminal, despite `deploy/firewall.sh`.

## Out of scope

These problems are out of scope:

- Anything that a user can do inside their own sandbox. This includes root through sudo, which is by design.
- Vulnerabilities in gVisor, Sysbox, Docker or the Linux kernel. Report these upstream.
- Deployments that ignore the documented setup. Examples: running with `runc`, or exposing the gateway key to browsers.

## Hardening in place

termiplus has these protections:

- The socket proxy denies every request by default. For every request that creates a container, it builds a new request. It uses only fields that it has checked.
- Each container has its own API key. The gateway key never reaches the containers.
- Containers use the gVisor or Sysbox runtime. termiplus refuses `runc`.
- The sandbox network has no access to private ranges, other terminals or the host.
- Service containers run as non-root with a read-only file system. All capabilities are dropped.
- The native Desktop and Browser connect through Open WebUI and its trusted terminal relay. The relay authenticates to the gateway with the gateway key. Container keys stay on the server.
- oauth2-proxy handles sign-in for the MCP plugin and the human console.
- Administrative tools are not in the tool list that a model receives (model discovery). A model cannot call them. This is also true when the user is an administrator.
- CI runs these checks: secret scanning (gitleaks), Go vulnerability scanning (govulncheck), image and configuration scanning (Trivy) and CodeQL.
- CI pins all third-party actions to commit SHAs.
- Changes reach `main` only through pull requests with all checks green.
- The maintainer must approve a release before it is published.

## Secret scanning

The history contains three known findings of the gitleaks rule `generic-api-key`. They are test placeholders, not secrets:

- Commit `cb289c8` put fixed hex keys into `cmd/mcp/startup_test.go`, `cmd/gateway/startup_test.go` and `cmd/sockproxy/main_test.go`. These keys open nothing. The tests now build their keys at run time.
- `.gitleaksignore` lists the three exact fingerprints. Gitleaks reads this file by default.
- A scan with `--ignore-gitleaks-allow` or with an external allowlist must exclude the same three fingerprints, and nothing more.

Report any other finding as described in [Reporting a vulnerability](#reporting-a-vulnerability).

## Workspace source identity

### Required host firewall behavior

The host firewall pins three values of every container on **both** `ot-sandbox` and `ot-offline`:

- the bridge port
- the Ethernet MAC address
- the IPv4 address

The host firewall also checks the ARP sender IP and the ARP sender MAC. Before bridge learning, it drops packets from unknown ports. It also drops packets with other EtherTypes, including IPv6.

Two host services keep the source pins current:

- The port watcher (`termiplus-portlock.service`) pins new ports as they appear.
- The firewall timer (`termiplus-firewall-watch.timer`) compares the pins with the Docker state every 20 seconds.

You, the operator, install and enable both host services. Keep both enabled. For the commands, see [Install the update](docs/deploy-alpha.md#install-the-update).

When the firewall replaces its rules, the source guard stays attached. It also stays attached when an update fails. If a Docker lookup fails, workspaces can lose their network connection for a time. During this time, the firewall blocks traffic. It does not allow it.

Port discovery reads Docker metadata and the network namespace IDs of the host. It does not trust the links that a workspace reports about itself. If the mapping from a host port to a container is unclear, the firewall denies that port.

### The 1.0.0 problem

Version 1.0.0 pinned service IPs and workspace MACs. It **did not pin workspace source IPs**.

This allowed the following attack:

1. An attacker has workspace root with raw-packet or network administration capabilities.
2. The attacker claims the IPv4 address of another workspace, with the attacker's own MAC.
3. The attacker redirects requests from the gateway. These requests include the victim's per-container bearer key.

The Sysbox policies in this repository are affected. gVisor without `--net-raw` does not allow this raw-packet attack. You still need the host source pins when you use gVisor.

The gateway sends a per-container bearer key with each request to a terminal. The key authenticates the request. It does not prove who answers. The HTTP peer does not prove its identity to the gateway.

The fix adds host source pins. It does not add a step in which the terminal proves its identity.

### Required actions

1. Treat workspace source IPs as untrusted, unless the source pins are installed and current.
2. Install the [host update](docs/deploy-alpha.md#host-source-identity-update) before you let untrusted workspaces run.
3. If you suspect that an attacker intercepted requests, treat the container keys of the affected workspaces as disclosed.
4. Replace the affected container keys. Rotate `KEY_SECRET` and recreate the workspaces during a planned interruption.

A firewall update does not revoke keys that an attacker already has. It does not remove a poisoned neighbour entry in the gateway. To remove it, see [If the bridge was attacked](docs/deploy-alpha.md#if-the-bridge-was-attacked).

### External egress proxies

An external egress proxy makes its own destination and identity checks. Termiplus does not contain the companion meter proxy. The host source pins do not check TLS server names or HTTP Host headers inside the CONNECT tunnels of that proxy. If you use such a proxy, make these checks in the proxy.

## Verifying a release

The release workflow creates an SBOM for every release image. If the repository is public at the time of the release, the workflow also signs every image keylessly with Sigstore cosign and adds a GitHub build provenance attestation. The desktop image then also gets a signed SBOM attestation.

A release from a private repository has no signature and no GitHub attestation. The commands below then fail. Compare the digests with the release notes instead.

Before you deploy, verify the images:

1. Pin the images by digest. The release notes list the digests.
2. Run the verification commands below.

```sh
cosign verify \
  --certificate-identity-regexp '^https://github.com/leon2003m/Termiplus/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/leon2003m/termiplus-gateway@sha256:<digest>
gh attestation verify oci://ghcr.io/leon2003m/termiplus-gateway@sha256:<digest> --repo leon2003m/Termiplus
```
