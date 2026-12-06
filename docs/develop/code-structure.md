# Code structure

## Structure conventions

Keep the Go package layering below intact so serving, management, pure domain logic, and shared infrastructure stay decoupled. Frontend boundaries are documented in [`console/README.md`](../../console/README.md#boundaries).

| Area | Scope | Convention |
| --- | --- | --- |
| `serving` | `internal/gateway/**` | Do not import `internal/access` or its subpackages so the gateway never depends on the management kit, principals, or management HTTP helpers. Pass what a surface needs in through `cmd/olp`. |
| `management` | `internal/access/**` | Import only `internal/access`, `internal/domain`, `internal/platform`, `internal/identity/authority`, and `management`. Do not import `internal/gateway` or feature modules. Only `cmd/olp` wires serving, features, and the management kit together. |
| `domain` | `internal/domain/**` | Pure vocabulary and logic. Import only `internal/domain` inside `internal/`, and avoid `net/http`, `database/sql`, `github.com/jackc/pgx`, and `github.com/valkey-io`. Take values in as arguments and do I/O in the caller. |
| `platform` | `internal/platform/**` | Shared infrastructure that features build on. Import only `internal/platform` and `internal/domain` inside `internal/`. |

Every other directory under `internal/` is named for the bounded context that
owns a behavior, including its SQL, validation and routes, while
`internal/access` remains the management kit with no feature logic inside it.
When a module separates management HTTP handlers from serving code, name that
subpackage `admin`. Split code by behavior rather than by arbitrary line count.
