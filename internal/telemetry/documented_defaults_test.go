package telemetry

import (
	"testing"
	"time"
)

// The numbers are telemetry.md's, written out.
func TestResolvedDefaults(t *testing.T) {
	c, err := Config{Dir: t.TempDir()}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if c.Retention != 14*24*time.Hour || c.SampleRate != 0.05 || c.MaxDiskBytes != 5<<30 || c.MaxMemoryBytes != 32<<20 {
		t.Errorf("Resolve = %+v, want 14 days, 5%%, 5 GiB on disk and 32 MiB in memory", c)
	}
}
