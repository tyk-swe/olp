package main

import (
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/plugin"
)

func init() { plugin.Register(antigravity.Adapter{Fetch: plugin.Fetch}) }

func main() {}
