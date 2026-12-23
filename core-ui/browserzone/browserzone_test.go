package browserzone

import (
	"net/http/httptest"
	"testing"
)

func TestFromRequestReadsOnlyRealZones(t *testing.T) {
	for value, want := range map[string]string{
		"Europe%2FBerlin": "Europe/Berlin", "UTC": "UTC", "": "", "Local": "", "..%2F..%2Fetc%2Fpasswd": "", "Mars%2FBase": "", "%zz": "",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Cookie", "gofastr_tz="+value)
		got := ""
		if z := FromRequest(r); z != nil {
			got = z.String()
		}
		if got != want {
			t.Errorf("cookie %q reads as %q, want %q", value, got, want)
		}
	}
	if z := FromRequest(httptest.NewRequest("GET", "/", nil)); z != nil {
		t.Errorf("no cookie reads as %v", z)
	}
}
