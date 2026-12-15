package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestBuildRelease(t *testing.T) {
	t.Parallel()
	b := built{
		module:   []byte{0, 255, 1},
		manifest: abi.Manifest{Version: "test", Profiles: []abi.Profile{{ID: "one"}, {ID: "two"}}, Origins: []string{"https://example.test"}},
	}
	at := time.Unix(123, 0)
	got := b.release("revision", at)
	if got.Digest != fmt.Sprintf("%x", sha256.Sum256(b.module)) || got.SizeBytes != int64(len(b.module)) ||
		got.ABIVersion != abi.Version || got.Version != b.manifest.Version || got.Commit != "revision" ||
		!got.ReviewedAt.Equal(at) || !slices.Equal(got.Profiles, []string{"one", "two"}) ||
		!slices.Equal(got.Origins, b.manifest.Origins) {
		t.Fatal(got)
	}
}

func TestRejectInvalidCommands(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"entry"}, {"check"}, {"unknown", "dir"}} {
		if err := run(args, io.Discard); err == nil {
			t.Error(args)
		}
	}
}
