package log

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// Without EnableMCP nothing reads the ring, so the plugin keeps none.
func TestRingSinkOnlyWithMCP(t *testing.T) {
	for _, mcp := range []bool{false, true} {
		p := New(Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff, EnableMCP: mcp})
		sinks, err := p.buildSinks(framework.NewApp(), p.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if (p.ring != nil) != mcp || len(sinks) != map[bool]int{false: 1, true: 2}[mcp] {
			t.Errorf("EnableMCP=%v: ring=%v, %d sinks", mcp, p.ring != nil, len(sinks))
		}
	}
}
