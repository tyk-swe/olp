package main

import (
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/plugin"
)

func init() { plugin.Register(plans.QwenTokenPlan()) }

func main() {}
