package localfirst

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/browserbuild"
)

// Both halves run in this one process.
func init() { browserbuild.InTest = true }

func testID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

func pad(i, size int) string { return fmt.Sprintf("%06d", i) + strings.Repeat("x", size-6) }
