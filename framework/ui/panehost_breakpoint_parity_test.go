package ui

import (
	"os"
	"regexp"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestPaneHostBreakpointParity(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("../headless/panehost.js")
	if err != nil {
		t.Fatal(err)
	}
	mq := regexp.MustCompile(`const MQ = '([^']+)';`).FindSubmatch(js)
	if mq == nil {
		t.Fatal("panehost.js declares no MQ constant")
	}
	media := regexp.MustCompile(`@media ([^{]+?) \{\n  \[data-cui-comp="ui-pane-host"\],`).FindAllStringSubmatch(paneHostCSS(style.DefaultTheme()), -1)
	if len(media) != 1 {
		t.Fatalf("want one @media rule collapsing the pane host grid, found %d", len(media))
	}
	if media[0][1] != string(mq[1]) {
		t.Errorf("the sheet collapses the grid at %s but the module switches to overlay at %s", media[0][1], mq[1])
	}
}
