package routeseg

import "testing"

func TestUnknownConstraintOverlapsAndPasses(t *testing.T) {
	if !Overlap("int", "bogus") || !Overlap("", "uuid") {
		t.Error("an unknown or empty constraint must overlap every other")
	}
	if !ConstraintOK(":id:bogus", "anything") {
		t.Error("an unknown constraint must pass at resolve; Valid refuses it at registration")
	}
}
