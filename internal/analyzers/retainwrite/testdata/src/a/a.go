package a

import "bytes"

type writer struct {
	last  []byte
	out   chan []byte
	queue [][]byte
}

type data = []uint8

func (w *writer) Write(p data) (int, error) {
	w.last = p                           // want "retainwrite:.*bytes.Clone"
	w.out <- p[1:]                       // want "retainwrite:"
	w.queue[0] = (p)[:1]                 // want "retainwrite:"
	w.queue = append(w.queue, nil, p[:]) // want "retainwrite:"
	w.last = append(w.last[:0], p...)
	w.out <- bytes.Clone(p)
	w.queue = append(w.queue, bytes.Clone(p))
	cp := make([]byte, len(p))
	copy(cp, p)
	w.queue[0] = cp
	local := writer{}
	local.last = p
	local.out <- p
	{
		p := bytes.Clone(p)
		w.last = p
	}
	{
		append := func(q [][]byte, p []byte) [][]byte { return q }
		w.queue = append(w.queue, p)
	}
	if len(p) > 42 {
		p = bytes.Clone(p)
		w.last = p
	}
	p = p[1:]
	w.last = p // want "retainwrite:"
	p = bytes.Clone(p)
	w.last = p
	return len(p), nil
}

type other writer

func (w *other) Write(p []byte) error {
	w.last = p
	return nil
}

type variadic writer

func (w *variadic) Write(p ...byte) (int, error) {
	w.last = p
	return len(p), nil
}

type customBytes []byte
type custom writer

func (w *custom) Write(p customBytes) (int, error) {
	w.last = p
	return len(p), nil
}

func (w *writer) Save(p []byte) (int, error) {
	w.last = p
	return len(p), nil
}

type count int
type counter writer

func (w *counter) Write(p []byte) (count, error) {
	w.last = p
	return 0, nil
}

type value writer

func (w value) Write(p []byte) (int, error) {
	w.last = p
	w.out <- p // want "retainwrite:"
	return len(p), nil
}

type indexed map[int][]byte

func (w indexed) Write(p []byte) (int, error) {
	w[0] = p // want "retainwrite:"
	return len(p), nil
}

type array [1][]byte

func (w array) Write(p []byte) (int, error) {
	w[0] = p
	return len(p), nil
}
