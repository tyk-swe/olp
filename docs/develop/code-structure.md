# Code structure

## Structure rules

`make lint` enforces the Go layering through the `depguard` rules in
`.golangci.yml`. Read the failure message and fix the code. Frontend boundaries
are enforced separately by ESLint and documented in
[`console/README.md`](../../console/README.md#boundaries).

| Rule | Scope | Constraint |
| --- | --- | --- |
| `serving` | `internal/gateway/**` (non-test) | Denies `internal/access` and all of its subpackages so the gateway never depends on the management kit, principals or management HTTP helpers. Pass what a surface needs in through `cmd/olp`. |
| `management` | `internal/access/**` (non-test) | Allows only `internal/access`, `internal/domain`, `internal/platform`, `internal/identity/authority`, and the top-level `management` package, denying `internal/gateway` and all feature modules. Only `cmd/olp` wires serving, features and the management kit together. |
| `domain` | `internal/domain/**` (non-test) | Allows only `internal/domain` inside `internal/`, and denies `net/http`, `database/sql`, `github.com/jackc/pgx` and `github.com/valkey-io`. Take values in as arguments and do I/O in the caller. |
| `platform` | `internal/platform/**` (non-test) | Allows only `internal/platform` and `internal/domain` inside `internal/` so shared infrastructure never imports a feature. |

Every other directory under `internal/` is named for the bounded context that
owns a behavior, including its SQL, validation and routes, while
`internal/access` remains the management kit with no feature logic inside it.
When a module separates management HTTP handlers from serving code, name that
subpackage `admin`. `funlen` caps functions at 100 lines and `revive` caps files
at 500 lines of code outside tests and generated `.gen.go` files. Split code by
behavior rather than by line count.
