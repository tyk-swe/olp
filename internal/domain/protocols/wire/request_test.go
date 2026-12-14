package wire_test

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestTransformationsReturnErrorsWithoutChangingSource(t *testing.T) {
	document, err := oif.ParseJSON([]byte(`{"model":"route","messages":[{"role":"user","content":"hello"}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	source, err := wire.NewRequest(wire.Chat, "route", false, document)
	if err != nil {
		t.Fatal(err)
	}
	before := source.OIF().Document()
	for _, invalid := range []json.RawMessage{json.RawMessage(`[`), json.RawMessage(`{"key":1,"key":2}`)} {
		next, err := source.WithField("messages", invalid)
		if err == nil || next != nil {
			t.Fatalf("invalid transformation produced %v, %v", next, err)
		}
		if source.OIF().Document() != before {
			t.Fatal("failed transformation changed immutable source")
		}
	}
	next, err := source.WithField("user", json.RawMessage(`"reader"`))
	if err != nil {
		t.Fatal(err)
	}
	if source.Field("user") != nil || !bytes.Equal(next.Field("user"), []byte(`"reader"`)) {
		t.Fatal("successful transformation changed its input")
	}
	if _, err := wire.NewRequest(wire.Chat, "route", false, oif.Document{}); err == nil {
		t.Fatal("invalid source was deferred")
	}
}

func TestValidatedStreamingRequestsRetainNativeBytesAndDelivery(t *testing.T) {
	for _, test := range []struct {
		format wire.Format
		body   string
	}{
		{wire.Chat, "{\n  \"mo\\u0064el\" : \"team-code\", \"stream\":true, \"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\n  \"\\u0065xtension\" : { \"number\":1.2300, \"model\":\"team-code\" }\n}"},
		{wire.Responses, "{\n  \"mo\\u0064el\" : \"team-code\", \"stream\":true, \"input\":\"hello\",\n  \"\\u0065xtension\" : { \"number\":1.2300, \"model\":\"team-code\" }\n}"},
		{wire.Anthropic, "{\n  \"mo\\u0064el\" : \"team-code\", \"stream\":true, \"max_tokens\":8, \"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\n  \"\\u0065xtension\" : { \"number\":1.2300, \"model\":\"team-code\" }\n}"},
	} {
		t.Run(string(test.format), func(t *testing.T) {
			document, err := oif.ParseJSON([]byte(test.body), oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			request, err := wire.NewRequest(test.format, "team-code", false, document)
			if err != nil {
				t.Fatal(err)
			}
			request.Stream = true
			validated := request.Validated()
			if !validated.IsValidated() || request.IsValidated() {
				t.Fatal("validation did not remain specific to the returned request")
			}
			native, err := oif.PrepareIdentity(validated.OIF(), wire.Descriptor(test.format, true), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(native.Document().Bytes(), []byte(test.body)) || !bytes.Equal(request.OIF().Source().Bytes(), []byte(test.body)) {
				t.Fatalf("native validation changed caller bytes %s", native.Document().Bytes())
			}
			if native.Request().Descriptor().Execution.Delivery != native.Descriptor().Execution.Delivery {
				t.Fatalf("validated native stream retained unary delivery %+v", native.Request().Descriptor().Execution)
			}
			if request.OIF().Descriptor().Execution.Delivery != wire.Descriptor(test.format, false).Execution.Delivery {
				t.Fatal("validation changed the input request's delivery")
			}
		})
	}
}

func TestModelTransformsInvalidateValidationWithoutBlessingNativeIdentity(t *testing.T) {
	body := []byte("{\n \"model\" : \"team-code\", \"input\":\"hello\", \"extension\": { \"model\" : \"team-code\", \"number\":1.2300 }\n}")
	document, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	request, err := wire.NewRequest(wire.Responses, "team-code", false, document)
	if err != nil {
		t.Fatal(err)
	}
	validated := request.Validated()
	rewritten, err := validated.WithField("model", json.RawMessage(`"native-model"`))
	if err != nil {
		t.Fatal(err)
	}
	if rewritten.IsValidated() || !validated.IsValidated() {
		t.Fatal("model transformation reused or damaged validation of the original document")
	}
	if !bytes.Equal(validated.Field("model"), []byte(`"team-code"`)) || !bytes.Equal(rewritten.Document()["model"], []byte(`"native-model"`)) || !bytes.Equal(rewritten.Field("extension"), validated.Field("extension")) {
		t.Fatalf("model transformation changed unrelated payload %s", rewritten.OIF().Document().Bytes())
	}
	if !bytes.Equal(rewritten.OIF().Source().Bytes(), body) || !bytes.Equal(validated.OIF().Document().Bytes(), body) {
		t.Fatal("transformation discarded or changed the native source")
	}
	revalidated := rewritten.Validated()
	if !revalidated.IsValidated() {
		t.Fatal("derived document could not receive its own validation")
	}
	if _, err := protocols.PrepareIdentity(revalidated, "native-model"); err == nil {
		t.Fatal("codec validation allowed model rewriting to claim native identity")
	}
}

func TestParseIntegralInt64RejectsFractionalRounding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{`0`, 0},
		{`-0.0`, 0},
		{`8192.0`, 8192},
		{`2.00`, 2},
		{`1e3`, 1000},
		{`1.5e2`, 150},
		{`-42.0`, -42},
		{`-9223372036854775808.0`, -9223372036854775808},
		{`9223372036854775807.0`, 9223372036854775807},
	} {
		got, ok := wire.ParseIntegralInt64(json.RawMessage(tc.raw))
		if !ok || got != tc.want {
			t.Errorf("ParseIntegralInt64(%s) = (%d, %t), want (%d, true)", tc.raw, got, ok, tc.want)
		}
	}
	for _, raw := range []string{
		``,
		`null`,
		`"1"`,
		`1.00000000000000001`,
		`1.5`,
		`1.5e0`,
		`1e-2`,
		`01`,
		`+1`,
		`1.`,
		`.5`,
		`1e`,
		`1e+`,
		`1e1000000`,
		`9223372036854775808.0`,
	} {
		if got, ok := wire.ParseIntegralInt64(json.RawMessage(raw)); ok {
			t.Errorf("ParseIntegralInt64(%s) = (%d, true), want false", raw, got)
		}
	}
	if _, ok := wire.ParseCount("1.00000000000000001"); ok {
		t.Fatal("ParseCount accepted fractional value that rounds in float64")
	}
	if got, ok := wire.ParseCount("12.0"); !ok || got != 12 {
		t.Fatalf("ParseCount(12.0) = (%d, %t), want (12, true)", got, ok)
	}
}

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
