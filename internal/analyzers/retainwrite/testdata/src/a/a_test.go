package a

type testWriter writer

func (w *testWriter) Write(p []byte) (int, error) {
	w.last = p
	return len(p), nil
}
