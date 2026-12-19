package settings

import (
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

func TestContrastMatchesWCAGReferenceValues(t *testing.T) {
	for _, tc := range []struct {
		a, b rgb
		want float64
	}{
		{white, black, 21},
		{rgb{0x77, 0x77, 0x77}, white, 4.48},
		{white, white, 1},
	} {
		if got := contrast(tc.a, tc.b); math.Abs(got-tc.want) > 0.01 {
			t.Errorf("contrast(%s, %s) = %.3f, want %.2f", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestNormalizeAccent(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		valid     bool
	}{
		{"", "", true},
		{" #2F64EE ", "#2f64ee", true},
		{"#ffff00", "", false},
		{"#fff", "", false},
		{"2f64ee", "", false},
		{"#2f64eg", "", false},
	} {
		got, err := normalizeAccent(tc.raw)
		if (err == nil) != tc.valid || (tc.valid && got != tc.want) {
			t.Errorf("normalizeAccent(%q) = %q, %v", tc.raw, got, err)
		}
	}
}

func TestAccentSurfacesMatchConsoleTheme(t *testing.T) {
	css, err := os.ReadFile("../../../console/src/styles/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	for token, surface := range map[string]rgb{"ink": consoleDark, "ink-hover": consoleDarkHover, "paper-hover": consoleLightHover} {
		if declaration := fmt.Sprintf("--color-%s: %s;", token, surface); !strings.Contains(string(css), declaration) {
			t.Errorf("tokens.css lacks %q, so derived accent shades may not clear contrast on that surface", declaration)
		}
	}
}
