package a

import "net/http"

type valueFlush struct{ http.ResponseWriter } // want `wrapwriter: valueFlush exposes Flush\(\) without FlushError\(\) error`

func (valueFlush) Flush()                        {}
func (*valueFlush) FlushError() error            { return nil }
func (v valueFlush) Unwrap() http.ResponseWriter { return v.ResponseWriter }

type pointerDispatch struct{ http.ResponseWriter }

func (pointerDispatch) Flush()             {}
func (*pointerDispatch) FlushError() error { return nil }

type valueDispatch struct{ http.ResponseWriter }

func (*valueDispatch) Flush() {}

type wrongResult struct{ http.ResponseWriter } // want `wrapwriter: wrongResult exposes Flush`

type otherError interface{ Error() string }

func (*wrongResult) Flush()                 {}
func (*wrongResult) FlushError() otherError { return nil }

type wrongParams struct{ http.ResponseWriter } // want `wrapwriter: wrongParams exposes Flush`

func (wrongParams) Flush()                {}
func (wrongParams) FlushError(bool) error { return nil }

type promoted struct{ flushingWriter } // want `wrapwriter: promoted exposes Flush`

type errorAlias = error
type flushMethods struct{}

func (flushMethods) Flush()                 {}
func (flushMethods) FlushError() errorAlias { return nil }

type promotedPair struct {
	http.ResponseWriter
	flushMethods
}

type returnsError struct{ http.ResponseWriter }

func (returnsError) Flush() error { return nil }

type takesArgument struct{ http.ResponseWriter }

func (takesArgument) Flush(bool) {}

func asWriter(w http.ResponseWriter) http.ResponseWriter {
	return &wrongResult{w}
}

func dispatchFlushers(next http.HandlerFunc, w http.ResponseWriter, fw flushingWriter, r *http.Request) {
	var v http.ResponseWriter = valueFlush{w}
	next(v, r)
	next(&valueFlush{w}, r)
	next(&pointerDispatch{w}, r)
	next(valueDispatch{w}, r)
	next.ServeHTTP(asWriter(w), r)
	makeWriter := asWriter
	next(makeWriter(w), r)
	next(wrongParams{w}, r)
	next(promoted{fw}, r)
	next(promotedPair{ResponseWriter: w}, r)
	next(returnsError{w}, r)
	next(takesArgument{w}, r)
	next(struct{ http.ResponseWriter }{w}, r)
}
