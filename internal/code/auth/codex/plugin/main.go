package main

import (
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/plugin"
)

func init() { plugin.Register(codex.Adapter{Fetch: plugin.Fetch}) }

func main() {}
