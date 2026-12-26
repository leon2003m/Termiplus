---
type: process
status: verified
verified: 2026-12-26 @ working tree
consumes: [../objects/identity/directory.md, ../objects/identity/identity-store.md, ../objects/workspaces/home-volume.md]
produces: [../objects/control-plane/departed.md, ../objects/storage/backup.md, ../objects/control-plane/audit-log.md]
---

# user-departure

A user who leaves Keycloak (disabled or deleted) has their homes archived after a grace period, and gets them back if re-enabled.

## Input → Movement → Output

On a timer, the MCP server lists all Keycloak users. Newly disabled users, and subjects known to the IdentityStore that Keycloak does not have (listing and direct lookup), become departed entries with a start time. Entries older than `MCP_DEPARTED_AFTER` are archived. For each of the subject's gateway user ids, the gateway tars every home into `BACKUP_DIR/archived/`. It then removes the home (only if the sockproxy allows it) and all of the user's containers. For a re-enabled user, the removed homes are restored from the archives recorded in the entry, but only where no home exists.

## Why this shape

Deletion is irreversible and Keycloak can be briefly wrong, so departure only starts a timer. A failed or empty user listing aborts the round instead of marking everyone departed. Archiving happens before removal. A home whose backup fails is never removed; the other homes and containers still are, and the attempt ends with an error, so it is retried. The home's workspaces are stopped before the backup and locked until the home is gone, so no write is lost. On return an existing home is never written: it may hold newer files. Home removal also needs `ALLOW_HOME_REMOVE=1` in the sockproxy, so a deployment can keep homes even after archiving. Every automatic action is audited with actor `termiplus`.

## Steps

1. `RunDeparted` runs every `MCP_DEPARTED_INTERVAL`, one run at a time: `internal/mcp/departed.go`, `cmd/mcp/main.go`.
2. `CheckDeparted`: list users, and stop on an error or an empty listing. Look up each missing user directly (`lookUpMissing`), and stop if more than half of the known subjects without a record are gone. Record `disabled` and `deleted`. For users who are back: delete the entry if no archive was tried, else set `returned_at`. Collect due entries, never of an enabled user.
3. Back: `restoreDeparted` sends the open receipts of each recorded user id to the gateway. The entry is deleted when all are `restored`. Otherwise it stays with the error and the next run tries again.
4. Due: `archiveDeparted` calls the gateway for each id from `gatewayUserIDs` (Open WebUI id and subject). It writes `unconfirmed` first and merges the answer, also the `homes` of a 502 (`GatewayBackend.UserHomes`).
5. Gateway control API `POST user/archive`, and `POST user/restore` with `{"homes":[{"home","backup"}]}`: `internal/gateway/control.go` (serveControl); error text redacted by `homesErrorText` and `restoreErrorText`.
6. `archiveUser` → `archiveHome` per persistent home: lock and stop its workspaces, back it up as `archived`, remove it with `removeHomeLocked`, unlock. A home is reported as kept only if the removal was refused (403/409) and the volume is still there; without a clear outcome it is `removed` with an error (`errRemovalUnknown`). Then remove the other containers of the user, except those of a home without a backup. Failures are joined and stop nothing: `internal/gateway/userhomes.go`.
   `user/archive` first removes the user's stored desktop sizes. If that fails it answers 502 and archives nothing, so the entry stays without `ArchivedAt` and the next run retries.
7. `restoreUser` reports each home as `restored`, `kept` (it exists), `incomplete` or `failed`. The absence check is under the home's locks (`putHome`). If the restore fails, `putHome` removes the home that it created. If it cannot, the answer is `incomplete`, and the MCP server keeps that on the receipt.
8. Admins can force, list, restore or resolve with `manage_departed`; `resolveDeparted` closes an open return without touching a home. Procedure: `docs/mcp.md`.

## If you change this

- **Hits:** data retention for real users, the backup layout (`archived/`), `AllowHomeRemove` in the sockproxy (`internal/sockproxy/validate.go:53` (AllowHomeRemove)), `internal/gateway/mcp_homes_e2e_test.go`, the departed file format.
- **Does not hit:** Keycloak (read-only), a user's own snapshots, the terminal request path.

## Surfaces

| Surface | Role |
|---|---|
| MCP timer | detects and schedules |
| Keycloak admin API | source of truth for users (read) |
| gateway control API | archives, removes, restores |
| sockproxy | allows or refuses home removal |
| admin console | `manage_departed` |

## See

- Objects: [Departed](../objects/control-plane/departed.md), [Backup](../objects/storage/backup.md), [Directory](../objects/identity/directory.md)
- Source: `internal/mcp/departed.go`, `internal/gateway/userhomes.go`

## Native integration update (2026-11-04)

The background watcher is retained. Manual departure actions are human-only, never chat tools; /ui/api/admin/departed checks role and CSRF. Source: internal/mcp/ui.go and server.go.
