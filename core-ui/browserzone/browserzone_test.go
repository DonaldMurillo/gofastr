package browserzone

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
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

// The reader's choice beats the app's default, a cookie that names nothing real changes neither, and
// a page follows the browser only when that is the choice.
func TestWithPrefersTheReadersChoice(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	noon := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, cookies string
		def           Display
		want          string
		follows       bool
	}{
		{"nothing known", "", Display{}, "12:00 PM UTC", true},
		{"browser known", "gofastr_tz=Europe%2FBerlin", Display{}, "1:00 PM CET", true},
		{"app default", "gofastr_tz=Europe%2FBerlin", Display{Zone: tokyo, Hours: i18n.Hour24}, "21:00 JST", false},
		{"chose UTC", "gofastr_tz=Europe%2FBerlin; gofastr_zone=UTC; gofastr_hours=24", Display{Zone: tokyo}, "12:00 UTC", false},
		{"chose the browser", "gofastr_tz=Europe%2FBerlin; gofastr_zone=browser; gofastr_hours=auto", Display{Zone: tokyo, Hours: i18n.Hour24}, "1:00 PM CET", true},
		{"browser chosen, not known yet", "gofastr_zone=browser", Display{Zone: tokyo}, "12:00 PM UTC", true},
		{"nonsense", "gofastr_zone=Mars%2FBase; gofastr_hours=25", Display{Zone: tokyo, Hours: i18n.Hour12}, "9:00 PM JST", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Cookie", c.cookies)
		ctx := With(app.WithRequest(r.Context(), r), c.def)
		if Follow(ctx) != "" {
			t.Errorf("%s: marked a page that wrote no time", c.name)
		}
		at := In(With(ctx, c.def), noon)
		got := strings.ReplaceAll(i18n.Time(ctx, at, i18n.TimeShort), "\u202f", " ") + " " + i18n.ZoneName(ctx, at)
		if _, follows := Zone(ctx); got != c.want || follows != c.follows {
			t.Errorf("%s: %q, follows %v; want %q, %v", c.name, got, follows, c.want, c.follows)
		}
		if marked := Follow(ctx) != ""; marked != c.follows {
			t.Errorf("%s: marked %v, want %v", c.name, marked, c.follows)
		}
	}
	if got := In(httptest.NewRequest("GET", "/", nil).Context(), noon.In(tokyo)); got.Location() != time.UTC {
		t.Errorf("In without With is in %v, want UTC", got.Location())
	}
}
