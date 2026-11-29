package plugin

import (
	"context"
	"encoding/json"

	"github.com/tyk-swe/olp/plugin/abi"
)

type HTTPRequest = abi.HTTPRequest

type HTTPResponse = abi.HTTPResponse

func Fetch(ctx context.Context, request HTTPRequest) (HTTPResponse, error) {
	var response HTTPResponse
	result, err := callHost(ctx, abi.CapabilityHTTP, request)
	if err != nil {
		return response, err
	}
	return response, json.Unmarshal(result, &response)
}
