package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestInitSecretsHelp(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	exit := runCLI(t.Context(), []string{"init-secrets", "--help"}, func(string) string { return "" }, &out, &stderr)
	if exit != 0 || !strings.Contains(out.String(), "--dir") || !strings.Contains(out.String(), "--database-dir") {
		t.Fatalf("help exited %d with stdout %q and stderr %q", exit, out.String(), stderr.String())
	}
}
