// Package fixtures preserves the language-neutral reference corpus used by
// the routing, stream, and token tests.
package fixtures

import "embed"

//go:embed clients/*.json routing/attempt-order.json streams/*.sse streams/*.json tokens/*.json vendors
var Files embed.FS
