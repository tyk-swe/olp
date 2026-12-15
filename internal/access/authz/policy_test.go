package authz

import "testing"

func TestOperationMethodsHandleOutOfRangeOperation(t *testing.T) {
	t.Parallel()
	for _, op := range []Operation{0, operationCount, Operation(255)} {
		if op.Delegable() {
			t.Errorf("Operation(%d).Delegable() = true, want false", op)
		}
		if op.InstallationWide() {
			t.Errorf("Operation(%d).InstallationWide() = true, want false", op)
		}
	}
}
