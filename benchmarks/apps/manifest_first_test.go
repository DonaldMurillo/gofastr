package apps_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestManifestBeforeAnyPageListsTheKit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(bootAndProbeHealthz(t, "full") + "/__gofastr/manifest.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`"ui-button"`, `"ui-callout"`, `"cui-reveal"`} {
		if !strings.Contains(string(body), name) {
			t.Errorf("status %d: a manifest built before the first page render (%d B) does not list %s", resp.StatusCode, len(body), name)
		}
	}
}
