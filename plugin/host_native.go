//go:build !wasip1

package plugin

import (
	"context"

	"github.com/tyk-swe/olp/plugin/abi"
)

func hostCall(context.Context, abi.Request) abi.Response {
	return answer(nil, &abi.Error{Code: "unavailable", Message: "OLP capabilities are available only inside OLP."})
}
