package n

import "bytes"

// A writer that is not a ResponseWriter answers nobody: quiet.
func bufferWrite(w *bytes.Buffer, store *sessionStore) {
	_ = store.Delete("x")
	w.Write([]byte("ok"))
}
