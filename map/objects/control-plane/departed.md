---
type: object
cluster: control-plane
universe: live
status: verified
verified: 2026-11-04 (native integration)
entity: internal/mcp/departed.go
---

# Departed

A user who is disabled in Keycloak, or who was known here and has since been deleted there. After `MCP_DEPARTED_AFTER`, their homes are archived and their containers (and, where allowed, homes) are removed. A re-enabled user gets the removed homes back, from the archives in the record. In code: `DepartedEntry`, `DepartedStore` (`MCP_DEPARTED_FILE`).

## Why this shape

Homes of people who left must not live forever, and they must not be deleted the moment someone is briefly disabled. So departure starts a timer instead of a deletion. Archiving runs before removal. The check **never concludes anything from a partial or empty user listing**: it ends with an error before any change, because a Keycloak outage must not look like everyone leaving, and it would hide who is enabled again. A user who is missing in the listing is looked up directly (`lookUpMissing`): only a definite 404 counts as deleted, and an error leaves that user alone. If more than half of the known subjects without a record are gone, the round ends without a change, because a wrong realm looks like that. The record is the only place that says which home exists only as an archive, so it is closed only when every such home is reported restored, or by an admin (`resolve`).

## Shape

- Entry: subject, reason (`disabled` | `deleted` | `admin` when forced by `manage_departed`), first seen, `returned_at` (enabled again, restore still open), last error, and `result`: per gateway user id the homes with archive id and `removed` / `restored`. Receipts of removed homes are merged over all attempts. One is replaced only by a newer archive of the same volume (`created` is older than the receipt: `sameVolume`), so the home was never removed.
- `incomplete` on a receipt: a restore of it did not finish. It is written to disk before each restore call. A later `kept` does not clear it; the error repeats it until the home is restored or an admin resolves the record.
- `unconfirmed` in a result: an archive call ended without a usable answer. It is written to disk before each call, so a crash leaves it behind. It keeps the record open after the return.
- A user who is enabled is never archived. One who leaves again with an open record starts a new grace period and keeps the receipts.
- `RunDeparted` runs `CheckDeparted` every `MCP_DEPARTED_INTERVAL` (default 6 h). One run at a time.
- Requires `MCP_KC_ADMIN_URL` ([Directory](../identity/directory.md)) and the [IdentityStore](../identity/identity-store.md).
- Actions go to the gateway's `/control/v1/user/archive` and `user/restore`, and are audited with actor `termiplus`. Admins drive them with `manage_departed`.

Citations: `internal/mcp/departed.go` (DepartedEntry, departedResult, DepartedStore, RunDeparted, CheckDeparted, lookUpMissing, archiveDeparted, restoreDeparted, resolveDeparted, departedTools), `cmd/mcp/main.go`, `internal/gateway/userhomes.go` (archiveUser, restoreUser); tests `internal/mcp/departed_test.go`, `internal/mcp/departed_return_test.go`, `internal/mcp/departed_lookup_test.go`

## Connected to

- **owns:** the departed file
- **owned-by:** the MCP server
- **joins:** [Directory](../identity/directory.md), [IdentityStore](../identity/identity-store.md), [Backup](../storage/backup.md) (`archived/`), [Home volume](../workspaces/home-volume.md), [Audit log](audit-log.md)
- **looks-like-but-is-not:** a user's own snapshot ([Backup](../storage/backup.md) `snapshots/`)

## If you change this

- **Hits:** user data retention, the gateway user archive endpoints, `AllowHomeRemove` in the sockproxy, `internal/gateway/mcp_homes_e2e_test.go`
- **Does not hit:** Keycloak itself (read-only here)

## Surfaces

| Surface | Role |
|---|---|
| timer in MCP | runs it |
| admin `manage_departed` | inspects, forces, restores, resolves |
| console, "Homes that were not restored" | lists open returns; restore again, mark as resolved |

## See

- Source: `internal/mcp/departed.go`
- Process: [user-departure](../../processes/user-departure.md)

## Native integration update (2026-11-04)

manage_departed is excluded from model calls, including admins. The watcher remains; human console API /ui/api/admin/departed uses invoke with admin/CSRF checks. Source: internal/mcp/ui.go and server.go:modelTool.
