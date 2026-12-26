---
type: object
cluster: storage
universe: live
status: verified
verified: 2026-12-26 @ working tree
entity: internal/gateway/backups.go
---

# Backup

A gzip-compressed tar of one [home volume](../workspaces/home-volume.md), stored by the gateway under `BACKUP_DIR`. It is either a user's **snapshot** or the **archive** of a departed user's home. In code: `gateway.Backup`, `backupStore`.

## Why this shape

Homes are Docker volumes, so a reset or a departure would otherwise destroy data for good. The gateway already streams homes as tars (`exportHome`). A backup is that same stream, written to a file. Snapshots and archives use separate directories, because snapshots are pruned to the last N and archives must never be pruned. The directory path contains the volume name (which carries the user hash) and is validated against `naming.VolumeName`, so one user's request can never name another user's backup.

## Shape

- Layout: `<BACKUP_DIR>/snapshots/<volume>/<id>.tar.gz` (kept: `SNAPSHOT_KEEP`, default 5) and `<BACKUP_DIR>/archived/<volume>/<id>.tar.gz`.
- Id: UTC creation time, `20261016T221500Z`, with a suffix `-001`… inside one second. Ids sort in creation order and are never reused.
- A create that would prune the oldest snapshot is refused (409) unless it carries `?prune=<id>`, where `<id>` is the newest snapshot to delete (at position `keep` in the newest-first list). Only that one and older ones are deleted, so a second yes for the same list gets 409. The MCP server sends it only for a console request with `?prune=<id>`, which the page sends after the person chose "Replace oldest" (`internal/mcp/ui.go`; `manageSnapshots` needs `_confirmed` and `_prune`, and tool arguments cannot set either). The gateway checks the limit and the ID under the store lock (and once before it writes the archive). The console answers 409 at the limit. A wipe at the limit answers 409 "delete a backup first".
- Tar entries are `user/...`, the `exportHome` format. Restores go back through the [archive helper](../workspaces/archive-helper.md), which filters uploaded tars.
- A backup is stored only if a restore can put it back (`exportBackup`, `copyBackup`): complete tar end marker, the entry rules of `internal/hometar` (shared with the sockproxy), and `snapshotStreamMax` with sparse holes counted. A refusal names the entry (422, wipe 409).
- `restoreBackup` runs the same check over the whole stored file, up to the gzip checksum, before it stops a workspace. A failure during the extraction answers that the home may be mixed and names the backup (`errPartialRestore`). A home that the restore created itself is removed again (`errNewHomeRemoved`), or reported as incomplete if that fails (`errHomeIncomplete`).
- A wipe and a departure archive hold the home's locks from the stop until the volume is gone (`lockHomeTracked`, `removeHomeLocked`).
- A broken stream aborts the connection at every hop (sockproxy `forwardStream`, gateway downloads, console download), so a cut archive never ends like a whole one.
- A snapshot restore stops the workspaces that use the home. Afterwards `serveHomeControl` starts again only those it stopped (`importHome`, `restartPolicies`), also after a failed restore, and answers `restarted` if any ran. A departed user's restore starts nothing.
- The gateway finishes a control `POST` (restore, wipe, reset) after the client disconnects (`finishPost` in `internal/gateway/control.go`), but not `user/archive`, which the MCP server retries. The console does the same in `internal/mcp/ui.go`.
- Snapshots and departed archives share export admission and byte limits: one running or queued export per user, global export slots, a deadline, and (when configured) caps on raw tar bytes and cumulative logical member sizes. Oversized sparse members are refused before reading their body.
- Snapshot list, download, delete and restore are refused (404) while the home volume exists with another user's owner label; a failed volume check answers 502. An absent volume passes, so snapshots stay reachable after the home is gone.
- `<BACKUP_DIR>/settings/` holds the users' desktop sizes ([Policy](../workspaces/policy.md)). It is not a backup: the store reads only `snapshots/` and `archived/`.
- Without `BACKUP_DIR`, snapshots, user archives and departed handling answer "not configured". The MCP overlay sets it to `/data/backups`.

Citations: `internal/gateway/backups.go:20-27` (doc comment), `:36` (id regexp), `:46` (Backup), `:52` (backupStore), `:59` (newBackupStore), `:71` (homeDir), `:134` (create), `internal/gateway/gateway.go:57-59`, `:200-201`, `cmd/gateway/main.go:78-79`, `internal/gateway/userhomes.go`: `restoreBackup`, `archiveUser`, `restoreUser`, `serveHomeControl`, `snapshotOwnerOK`; `internal/gateway/homes.go`: `exportHome`, `copyHomeArchive`, `snapshotStreamMax` (the cap for a snapshot download and for a restore after gunzip: `EXPORT_MAX_BYTES`, else 64 GiB), `limitedReader`, `ownedVolume`, `checkHomeOwner`; `internal/gateway/data_safety_test.go`; `deploy/docker-compose.mcp.yml:118`.

## Connected to

- **owns:** the files under `BACKUP_DIR`
- **owned-by:** the gateway
- **joins:** [Home volume](../workspaces/home-volume.md), [Archive helper](../workspaces/archive-helper.md), [Departed](../control-plane/departed.md), [MCP tools](../control-plane/mcp-tools.md) (`manage_snapshots`, `reset_workspace`)
- **looks-like-but-is-not:** the archive helper container (`ot-a-…`), which only mounts a home; and an off-host backup of the host, which termiplus does not make

## If you change this

- **Hits:** the tar format of `exportHome`/`importHome`, `manage_snapshots`, departed archiving, the console's snapshot list, `internal/gateway/backups_test.go`
- **Refusal tests:** `internal/gateway/refusals_test.go` shows that hostile snapshot IDs, foreign homes and wrong methods are refused and keep the backup files unchanged
- **Does not hit:** the sockproxy rules (backups are files in the gateway container, not Docker objects)

## Surfaces

| Surface | Role |
|---|---|
| gateway control API `workspaces/<ws>/home/...`, `user/archive`, `user/restore`, `user/archives` | creates, lists, restores |
| host operator | backs up the `BACKUP_DIR` volume |

## See

- Source: `internal/gateway/backups.go`, `internal/gateway/userhomes.go`
- Process: [user-departure](../../processes/user-departure.md)

## Native integration update (2026-11-04)

Snapshot pruning, deletion and restoration are human-only. Model creation strips every `_` argument and cannot set a prune ID; capacity fails without removing older backups. Source: internal/mcp/server.go:callTool; internal/gateway/mcp_homes_e2e_test.go:TestMCPSnapshots.
