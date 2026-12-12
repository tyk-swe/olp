package resourcehttp

import (
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/resources"
)

type RetainedDispatchRequest struct {
	Call        *kernel.Call
	Pin         *kernel.Pin
	Endpoint    retained.Endpoint
	Resource    *resources.Resource
	Parent      *resources.Resource
	URL         string
	Body        []byte
	ContentType string
	Lifecycle   *resources.Lifecycle
	Fail        func(*fault.Error)
}
