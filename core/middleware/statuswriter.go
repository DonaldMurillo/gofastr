package middleware

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
)

var errNoHijacker = errors.New("middleware: underlying ResponseWriter does not implement http.Hijacker")

func hijackUnderlying(w http.ResponseWriter, fallback error) (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, fallback
}

func pushUnderlying(w http.ResponseWriter, target string, opts *http.PushOptions) error {
	if pu, ok := w.(http.Pusher); ok {
		return pu.Push(target, opts)
	}
	return http.ErrNotSupported
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.ResponseWriter.WriteHeader(code)
	w.status, w.wroteHeader = code, true
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) WriteString(s string) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return io.WriteString(w.ResponseWriter, s)
}

func (w *statusRecorder) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return writePreFlateOrRaw(w.ResponseWriter, flateBytes, rawCRC, raw)
}

func (w *statusRecorder) latchImplicit() {
	if !w.wroteHeader {
		w.status, w.wroteHeader = http.StatusOK, true
	}
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type statusWriter struct{ statusRecorder }

func newStatusWriter(w http.ResponseWriter) *statusWriter {
	return &statusWriter{statusRecorder{ResponseWriter: w, status: http.StatusOK}}
}

func (w *statusWriter) ReadFrom(src io.Reader) (int64, error) {
	return copyResponse(w, w.ResponseWriter, src)
}

func writeFirstChunk(dst io.Writer, b []byte) (int64, error) {
	written, err := dst.Write(b)
	if err != nil {
		return int64(written), err
	}
	if written != len(b) {
		return int64(written), io.ErrShortWrite
	}
	return int64(written), nil
}

func nonEOF(err error) error {
	if err == io.EOF {
		return nil
	}
	return err
}

func copyResponse(wrapped io.Writer, underlying http.ResponseWriter, source io.Reader) (int64, error) {
	var first [1]byte
	for {
		count, readErr := source.Read(first[:])
		if count > 0 {
			written, err := writeFirstChunk(wrapped, first[:count])
			if err != nil {
				return written, err
			}
			if readErr != nil {
				return written, nonEOF(readErr)
			}
			copied, err := io.Copy(underlying, source)
			return written + copied, err
		}
		if readErr != nil {
			return 0, nonEOF(readErr)
		}
	}
}

func (w *statusWriter) Flush() { _ = w.FlushError() }
func (w *statusWriter) FlushError() error {
	w.latchImplicit()
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return hijackUnderlying(w.ResponseWriter, http.ErrNotSupported)
}
func (w *statusWriter) Push(target string, opts *http.PushOptions) error {
	return pushUnderlying(w.ResponseWriter, target, opts)
}
