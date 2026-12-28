package exportfmt

import (
	"bytes"
	"net/http"
	"strings"
	"unicode"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

// MaxBytes is the maximum uncompressed export payload size in bytes (32 MiB).
const MaxBytes = 32 << 20

// BoundedBuffer buffers export output up to MaxBytes and returns an HTTP 422
// export_too_large problem if a write would exceed the limit.
type BoundedBuffer struct {
	bytes.Buffer
	Kind string
}

// Write appends data to the buffer unless doing so would exceed MaxBytes.
func (b *BoundedBuffer) Write(data []byte) (int, error) {
	if len(data) > MaxBytes-b.Len() {
		return 0, problem.Fail(http.StatusUnprocessableEntity, "export_too_large", "Narrow the filters to produce a "+b.Kind+" export of at most 32 MiB.")
	}
	return b.Buffer.Write(data)
}

// SanitizeCSVCell neutralizes spreadsheet formula injection by prefixing a
// single quote when the value starts with '=', '+', '-', or '@' after trimming
// leading Unicode spaces, control runes, and U+FEFF, or when the raw value
// starts with '\t', '\r', or '\n'.
func SanitizeCSVCell(value string) string {
	start := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\uFEFF' })
	if start != "" && strings.ContainsRune("=+-@", rune(start[0])) ||
		strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") {
		return "'" + value
	}
	return value
}
