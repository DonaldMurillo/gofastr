package uinodev1

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidationPreviewRuneBoundary(t *testing.T) {
	prefix := strings.Repeat("a", maxErrInputLen-3) + "é"
	_, err := Validate(fmt.Appendf(nil, `{"component":%q}`, prefix+"本語tail"), DefaultLimits())
	want := fmt.Sprintf("uinodev1: component: unknown component %q (not in the ui.node.v1 closed enum)", prefix+"...(truncated)")
	if err == nil || err.Error() != want {
		t.Errorf("validation error = %v, want %s", err, want)
	}
}
