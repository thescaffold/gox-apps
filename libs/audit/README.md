# audit

Go/Goose microservice for audit logging and activity aggregation.

## Overview

`audit` records every create/update/delete event emitted by other services and exposes a paginated activity feed. A background `SummaryBatch` runs hourly (and on `apps.cron.heartbeat.hourly`) to aggregate log metrics.

## Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET | `/` | Health check |
| GET | `/activities` | Paginated list of described audit log entries |
| GET/POST/PATCH/DELETE | `/log` | CRUD for raw audit log records |

### Append-only

`record.EnableAppendOnly(db)` installs a Postgres trigger that refuses UPDATE and DELETE on `AuditLogs` (except `record.Purge`) and makes the API's update and delete routes answer 403. A host that installs its own trigger calls `record.DeclareAppendOnly()` instead: the routes answer 403 and its trigger is left alone.

Retention is the host's: `record.Purge(db, cutoff)` deletes the entries from before `cutoff` in one transaction, and `record.PurgeBatch(db, cutoff, limit)` at most `limit` of them, oldest first, for a job that repeats it until it answers fewer than `limit`.

## Entities

- **Log** — userId, clientId, workspaceId, group, service, entityId, entityName, action, desc, meta, status

## Event Subscriptions

| Pattern | Handler |
|---------|---------|
| `*.*.*.after-insert` | creates audit log |
| `*.*.*.after-update` | creates audit log |
| `*.*.*.after-delete` | creates audit log |
| `apps.cron.heartbeat.hourly` | runs SummaryBatch |
| `apps.cron.heartbeat.weekly/monthly/yearly` | creates audit log |

## Background Jobs

**SummaryBatch** — aggregates log counts by service, entity, and action over the previous hour. Enabled when `AUDIT_BATCH_TOGGLE=on` (or unset).

| Variable | Default | Description |
|----------|---------|-------------|
| `AUDIT_BATCH_TOGGLE` | `on` | Set to anything other than `on` to disable the batch |

## Module

```go
import "github.com/thescaffold/gox-apps/libs/audit/app"

app.AppModule{}
```

## Development

```bash
go test ./...
go build ./...
```
