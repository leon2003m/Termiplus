---
type: object
cluster: control-plane
universe: live
status: verified
verified: 2026-11-04 (native integration)
entity: internal/mcp/audit.go
---

# Audit log

A JSON-lines file of every MCP tool call that can change something, whether it ran, failed or was refused, from chat and the console alike (`MCP_AUDIT_FILE`). In code: `AuditLog`, `AuditEntry`.

## Why this shape

Lifecycle actions may be requested by a model and confirmed by a human;
administration is human-only. Both need a record of who changed what. Read-only calls and calls still waiting for confirmation are left out, so the log stays about changes. Size-capped rotation (`<file>.1`) keeps at most two files' worth of history without a log daemon.

## Shape

- Entry: time, actor (user id, or `termiplus` for automatic jobs), subject, tool, args (capped at 4 KiB of JSON), outcome (`ok` | `error` | `denied`), error. A `denied` entry keeps no args and at most 256 bytes of error, so refusals any signed-in user can produce cannot rotate real changes out (`audit_test.go:TestAuditDenialsCannotRotateOutChanges`).
- A failed rotation loses no entry: the old descriptor stays in use, the file grows past its limit, and every further entry retries the step that failed (rename, or opening the new file). `Append` still returns `errAuditRotation`, which the server logs (`audit_test.go:TestAuditSurvivesFailedRotation`).
- `MCP_AUDIT_MAX_MB` (default 5). Read with `get_audit_log` (admin), at most 500 entries.

Citations: `internal/mcp/audit.go:1-30` (doc comment), `:32` (AuditEntry), `:43` (AuditLog), `:76` (Append), `:104` (rotate), `:208` (audit), `cmd/mcp/main.go:103-104`

## Connected to

- **owns:** the audit file
- **owned-by:** the MCP server
- **joins:** [MCP tools](mcp-tools.md), [Departed](departed.md)
- **looks-like-but-is-not:** the gateway's request logs (stdout)

## If you change this

- **Hits:** `get_audit_log`, the console audit view, `internal/mcp/audit_test.go`
- **Does not hit:** the gateway

## Surfaces

| Surface | Role |
|---|---|
| MCP server | appends |
| admin | reads |

## See

- Source: `internal/mcp/audit.go`

## Native integration update (2026-11-04)

Administrative audit queries are human-only. Model tool discovery/calls never expose get_audit_log. Source: internal/mcp/server.go:modelTool; console retains invoke auditing.
