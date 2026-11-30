package netguard

import (
	"errors"
	"testing"
)

// Every refusal of an internal host or address is marked ErrInternalTarget,
// so a caller can show a fixed text instead of the address; the other
// refusals are not.
func TestInternalTargetRefusalsAreMarked(t *testing.T) {
	for _, raw := range []string{"https://localhost/h", "https://db.internal/h", "https://127.0.0.1/h", "https://[::1]/h", "https://10.0.0.1/h"} {
		if err := CheckOutboundURL(raw, "test", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v, want ErrInternalTarget", raw, err)
		}
	}
	for _, raw := range []string{"", "ftp://example.com/h", "https://user:pw@example.com/h", "https:///h"} {
		if err := CheckOutboundURL(raw, "test", false); err == nil || errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v, want a refusal not marked internal", raw, err)
		}
	}
	if err := dialCheck("test")("tcp", "127.0.0.1:80", nil); !errors.Is(err, ErrInternalTarget) {
		t.Errorf("dial check = %v, want ErrInternalTarget", err)
	}
}
