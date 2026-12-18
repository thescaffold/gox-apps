# forms

Go/Goose microservice for dynamic form definitions and submissions.

## Overview

`forms` stores form schemas, their fields, form types, and submission logs. Other services use it to define configurable input structures without code changes.

## Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET/POST/PATCH/DELETE | `/forms` | Form CRUD |
| GET/POST/PATCH/DELETE | `/formfields` | FormField CRUD |
| GET/POST/PATCH/DELETE | `/formlogs` | FormLog CRUD |
| GET/POST/PATCH/DELETE | `/formtypes` | FormType CRUD |

## Entities

- **Form** — name, type, fields, status
- **FormField** — formId, name, type, validation, order
- **FormLog** — formId, userId, data, status
- **FormType** — name, meta

## Module

```go
import "github.com/thescaffold/gox-apps/libs/forms/app"

app.AppModule{}
```

## Submission hooks

A host acts on each submission (`POST /one/:id`) by registering a hook:

```go
import "github.com/thescaffold/gox-apps/libs/forms/pkg/submission"

remove := submission.OnSubmit(func(ctx context.Context, s submission.Submission) error {
	// s.FormID, s.WorkspaceID, s.Values (field key → stored value), s.LogIDs, s.IP, s.UserID, s.At
	return nil
})
```

Hooks run in the order registered, after the submission's rows are stored. If one fails, the others still run and the submitter gets a 500, but the submission stays stored: a hook that must not lose work should hand it to a queue and return.

## Development

```bash
go test ./...
go build ./...
```
