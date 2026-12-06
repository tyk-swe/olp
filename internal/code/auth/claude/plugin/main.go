package main

import (
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/plugin"
)

func init() { plugin.Register(claude.Adapter{Fetch: plugin.Fetch}) }

func main() {}
