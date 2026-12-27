package a

import (
	"fmt"
	"net/url"
)

// Test files are skipped per repo analyzer policy (pathflow.IsTestFile).
func testFixtureDirect(v url.Values) string {
	return fmt.Sprintf(v.Encode(), 1)
}
