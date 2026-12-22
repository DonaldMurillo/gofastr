// Package browserbuild tells an App running in its visitor's own browser from
// one on a server.
package browserbuild

import (
	"os"
	"runtime"
)

// InTest, set only by a test, makes a native program count as a browser build.
var InTest bool

// Here reports whether this program is a `gofastr build --target=browser`
// build in a browser. No server can be one.
func Here() bool {
	return InTest || runtime.GOOS == "js" && os.Getenv("GOFASTR_WASM_HOST") == "browser"
}
