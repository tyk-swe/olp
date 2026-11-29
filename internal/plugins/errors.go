package plugins

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

var ErrNotSent = errors.New("the request was not sent")

const (
	CodeModuleInvalid   = "plugin_module_invalid"
	CodeABIUnsupported  = "plugin_abi_unsupported"
	CodeManifestInvalid = "plugin_manifest_invalid"
	CodeDialectUnknown  = "plugin_dialect_unknown"
	CodeTimedOut        = "plugin_timed_out"
	CodeFailed          = "plugin_failed"
	CodeNotInstalled    = "plugin_not_installed"
	CodeNotApproved     = "plugin_not_approved"
	CodeProfileUnknown  = "plugin_profile_unknown"
	CodePinned          = "plugin_pinned"
)

func refuse(code, message string) *problem.Problem {
	return &problem.Problem{Status: http.StatusUnprocessableEntity, Code: code, Detail: message}
}

func refuseField(code, field, message string) *problem.Problem {
	return &problem.Problem{Status: http.StatusUnprocessableEntity, Code: code, Field: field, Detail: message}
}

func refuseTimedOut(limit time.Duration) *problem.Problem {
	return refuse(CodeTimedOut, fmt.Sprintf("The plugin exceeded its %s time limit.", limit))
}

func notSent(err error) error {
	return fmt.Errorf("%w: %w", ErrNotSent, err)
}
