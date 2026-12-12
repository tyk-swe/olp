package publication

import (
	"errors"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

type Incompatibility struct{ Cause error }

func (e *Incompatibility) Error() string { return e.Cause.Error() }
func (e *Incompatibility) Unwrap() error { return e.Cause }

func FieldError(err error, field, detail string) error {
	if _, ok := errors.AsType[*Incompatibility](err); ok {
		return problem.Invalid(field, detail)
	}
	return err
}
