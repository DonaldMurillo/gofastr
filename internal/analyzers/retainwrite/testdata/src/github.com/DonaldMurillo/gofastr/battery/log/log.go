package log

import "bytes"

type webhookSink struct{ queue [][]byte }

func (s *webhookSink) Write(entry []byte) error {
	s.queue = append(s.queue, entry) // want "retainwrite:.*bytes.Clone"
	s.queue = append(s.queue, bytes.Clone(entry))
	return nil
}
