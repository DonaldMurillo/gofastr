package responsestatus

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

const (
	Min = 200
	Max = 999
)

func Valid(code int) bool {
	return code >= Min && code <= Max
}

func OutOfRangeLiteral(value any) bool {
	var code float64
	switch n := value.(type) {
	case int:
		code = float64(n)
	case int64:
		code = float64(n)
	case float64:
		code = n
	case json.Number:
		f, err := n.Float64()
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return false
		}
		code = f
	default:
		return false
	}
	if code == 0 {
		return false
	}
	if !(code >= math.MinInt32 && code <= math.MaxInt32) {
		return true
	}
	return !Valid(int(math.Floor(code))) || !Valid(int(math.Ceil(code)))
}
