package main

import (
	"github.com/tyk-swe/olp/internal/codemode/antigravityauth"
	"github.com/tyk-swe/olp/plugin"
)

func init() { plugin.Register(antigravityauth.Adapter{Fetch: plugin.Fetch}) }

func main() {}
