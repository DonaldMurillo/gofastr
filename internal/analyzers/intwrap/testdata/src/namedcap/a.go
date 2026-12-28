package namedcap

import (
	"io"
	"math"
	"time"
)

type limits struct{ maxPage struct{ value int64 } }

func ttl(secs int64, l limits) time.Duration {
	if secs > l.maxPage.value {
		secs = 0
	}
	return time.Duration(secs) * time.Second
}

func ttl2(secs, perUnit int64) time.Duration {
	if secs > math.MaxInt64/perUnit {
		return 0
	}
	return time.Duration(secs) * time.Second
}

func maxFor(k string) int64 { return 5 }

func Read(r io.Reader, n int64, kind string) io.Reader {
	if n > maxFor(kind) {
		return nil
	}
	return io.LimitReader(r, n+1)
}

func Page(page, size int, maxPage, used int) int {
	if page > maxPage-used {
		return 0
	}
	return (page - 1) * 20 * size
}

func Page2(page, size, maxRows, used int) int {
	if page > maxRows-used || size > maxRows-used {
		return 0
	}
	offset := (page - 1) * size
	return offset
}
