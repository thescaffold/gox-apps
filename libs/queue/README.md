# queue

Go/Goose microservice for distributed job queuing.

## Overview

`queue` implements a database-backed FIFO job queue. Services push jobs and pop them in priority order. Job execution is tracked via Log records. Queue metadata (name, priority, concurrency) is managed through the Queue resource.

## Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET/POST/PATCH/DELETE | `/jobs` | Job CRUD |
| GET/POST/PATCH/DELETE | `/logs` | Log CRUD |
| GET/POST/PATCH/DELETE | `/queues` | Queue CRUD |
| POST | `/` | Push a new job onto a queue |
| GET | `/pop` | Pop the next due job from a queue |
| PATCH | `/log` | Update a job execution log |

## Entities

- **Job** — queueId, name, payload, priority, status, scheduledAt
- **Log** — jobId, status, output, duration
- **Queue** — name, concurrency, status

## Module

```go
import "github.com/thescaffold/gox-apps/libs/queue/app"

app.AppModule{}
```

## Workers

Modules start their workers by passing their `Jobs` to `AppService.RegisterJob(s)` (notification does this when it is wired). A process that should consume no jobs, such as an admin-only process sharing the queue, sets `QUEUE_WORKERS=off` (or calls `app.ConsumeNoJobs()` before the modules register): `RegisterJob` then starts nothing, and pushing still works, so other processes run the jobs.

| Variable | Default | Description |
|----------|---------|-------------|
| `QUEUE_WORKERS` | on | `off`, `false` or `0`: start no workers in this process |
| `QUEUE_CLEANUP_INTERVAL` | `1h` | How often finished jobs are swept; `0` turns the sweep off |
| `QUEUE_RETENTION` | `168h` | How long finished jobs are kept |

## Development

```bash
go test ./...
go build ./...
```
