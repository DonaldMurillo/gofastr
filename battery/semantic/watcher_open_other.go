//go:build !unix

package semantic

import "os"

func openDirRoot(dir string) (*os.Root, error) { return os.OpenRoot(dir) }
