package wire_test

import (
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func FuzzParseIntegralInt64(f *testing.F) {
	for _, raw := range []string{
		"0", "-0.0", " 42\n", "12.00", "-1.5e2", "1200E-2", "1e+18",
		"9223372036854775807", "-9223372036854775808.0", "9223372036854775808", "-9223372036854775809",
		"1.00000000000000001", "1e-100", "0e99999999999999999999", "1e1000000",
		"", "null", `"1"`, "01", "+1", "1.", ".5", "1e+", "1/2",
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 256 {
			return
		}
		trimmed := strings.TrimSpace(raw)
		want, integral := exactJSONInteger(trimmed)
		if got, ok := wire.ParseIntegralInt64(json.RawMessage(raw)); ok != integral || ok && got != want {
			t.Fatalf("ParseIntegralInt64(%q) = (%d, %t), want (%d, %t)", raw, got, ok, want, integral)
		}
		count := integral && raw == trimmed && want >= 0
		if got, ok := wire.ParseCount(raw); ok != count || ok && got != want {
			t.Fatalf("ParseCount(%q) = (%d, %t), want (%d, %t)", raw, got, ok, want, count)
		}
	})
}

func exactJSONInteger(text string) (int64, bool) {
	var number json.Number
	if json.Unmarshal([]byte(text), &number) != nil || number.String() != text {
		return 0, false
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exp, err := strconv.Atoi(text[i+1:])
		if err != nil || exp < -512 || exp > 512 {
			return 0, !strings.ContainsAny(text[:i], "123456789")
		}
	}
	value, ok := new(big.Rat).SetString(text)
	if !ok || !value.IsInt() || !value.Num().IsInt64() {
		return 0, false
	}
	return value.Num().Int64(), true
}
