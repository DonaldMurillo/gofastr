package linux

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

func TestRefuseNavigationChecksEveryAction(t *testing.T) {
	allow := func(uri string) bool { return uri == "http://app.test/" }
	for _, tc := range []struct {
		name   string
		kind   uintptr
		main   bool
		uri    string
		refuse bool
	}{
		{"own navigation", policyNavigationAction, false, "http://app.test/", false},
		{"foreign navigation, any frame", policyNavigationAction, false, "https://other.test/frame?code=x", true},
		{"foreign new window", policyNewWindowAction, false, "https://other.test/", true},
		{"foreign main-frame response", policyResponse, true, "https://other.test/", true},
		{"foreign subframe response, refused at its action", policyResponse, false, "https://other.test/frame", false},
		{"own main-frame response", policyResponse, true, "http://app.test/", false},
		{"srcdoc frame", policyNavigationAction, false, "about:srcdoc", false},
		{"srcdoc new window", policyNewWindowAction, false, "about:srcdoc", true},
		{"unknown decision type", 9, true, "https://other.test/", false},
	} {
		if got := refuseNavigation(tc.kind, tc.main, tc.uri, allow); got != tc.refuse {
			t.Errorf("%s: refuse = %v, want %v", tc.name, got, tc.refuse)
		}
	}
	if refuseNavigation(policyNavigationAction, false, "https://other.test/", nil) {
		t.Error("nil AllowNavigation refused navigation")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	stopped := errors.New("dispatcher stopped")
	for _, test := range []struct {
		name         string
		closed       bool
		closeOnQueue bool
		dispatchErr  error
		wantCalls    int
	}{
		{name: "live", wantCalls: 1},
		{name: "already closed", closed: true},
		{name: "closes before UI dispatch", closeOnQueue: true},
		{name: "stopped", dispatchErr: stopped},
	} {
		t.Run(test.name, func(t *testing.T) {
			closed, calls := test.closed, 0
			err := closeNativeWindow(func() bool { return closed }, func(action func()) error {
				if test.dispatchErr != nil {
					return test.dispatchErr
				}
				closed = closed || test.closeOnQueue
				action()
				return nil
			}, func() { calls++ })
			if err != test.dispatchErr || calls != test.wantCalls {
				t.Fatalf("Close error=%v calls=%d; want %v / %d", err, calls, test.dispatchErr, test.wantCalls)
			}
		})
	}
	if err := errClosed(); err != desktop.ErrWindowClosed {
		t.Fatalf("closed refusal = %#v, want ErrWindowClosed", err)
	}
}

func TestGrantCaptureOnlyToTheAppsOwnPages(t *testing.T) {
	own := func(url string) bool { return url == "http://127.0.0.1:4000/record" }
	for _, c := range []struct {
		name   string
		device bool
		page   string
		origin func(string) bool
		want   bool
	}{
		{"own page", true, "http://127.0.0.1:4000/record", own, true},
		{"another site", true, "https://example.com/", own, false},
		{"screen capture", false, "http://127.0.0.1:4000/record", own, false},
		{"no page address", true, "", own, false},
		{"no origin rule", true, "http://127.0.0.1:4000/record", nil, false},
	} {
		if got := grantCapture(c.device, c.page, c.origin); got != c.want {
			t.Errorf("%s: grantCapture = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFrameErrorReportsAPositionThatCannotBeApplied(t *testing.T) {
	var refusal *desktop.Error
	if err := frameError(false, desktop.Frame{X: 40, Y: 0, Width: 800, Height: 600}); !errors.As(err, &refusal) || refusal.Code != desktop.CodeUnsupported {
		t.Errorf("a moved frame without placement: %v, want unsupported", err)
	}
	if err := frameError(false, desktop.Frame{Width: 800, Height: 600}); err != nil {
		t.Errorf("a frame read back and resized: %v, want nil", err)
	}
	if err := frameError(true, desktop.Frame{X: 40, Y: 30, Width: 800, Height: 600}); err != nil {
		t.Errorf("X11: %v, want nil", err)
	}
}
