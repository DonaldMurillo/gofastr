package live

import (
	"io"
	"net/http"
)

type fallbackWriter struct {
	http.ResponseWriter
	code int
}

func (w *fallbackWriter) WriteHeader(code int) {
	if w.code != 0 {
		return
	}
	if code != http.StatusNotFound {
		//gofastr:allow(statusrange) forwards a handler's status unchanged; net/http validates it
		w.ResponseWriter.WriteHeader(code)
	}
	if code >= 200 || code == http.StatusSwitchingProtocols {
		w.code = code
	}
}

func (w *fallbackWriter) Write(b []byte) (int, error) {
	if w.code == http.StatusNotFound {
		return len(b), nil
	}
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *fallbackWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.code == http.StatusNotFound {
		return io.Copy(io.Discard, src)
	}
	n, err := io.Copy(w.ResponseWriter, src)
	if n > 0 && w.code == 0 {
		w.code = http.StatusOK
	}
	return n, err
}

func (w *fallbackWriter) FlushError() error {
	if w.code == http.StatusNotFound {
		return http.ErrNotSupported
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil && w.code == 0 {
		w.code = http.StatusOK
	}
	return err
}

func (w *fallbackWriter) Flush() { _ = w.FlushError() }

func (w *fallbackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
