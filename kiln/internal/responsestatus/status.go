package responsestatus

import (
	"encoding/json"
	"fmt"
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

func Literal(v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		if i := int(n); int64(i) == n {
			return i, nil
		}
	case json.Number:
		if i, err := strconv.Atoi(string(n)); err == nil {
			return i, nil
		}
		f, err := n.Float64()
		if err == nil && json.Valid([]byte(n)) {
			if i, ok := integralFloat(f); ok {
				return i, nil
			}
		}
	case float64:
		if i, ok := integralFloat(n); ok {
			return i, nil
		}
	}
	return 0, fmt.Errorf("expected int, got %T", v)
}

func integralFloat(n float64) (int, bool) {
	if !(n >= math.MinInt32 && n <= math.MaxInt32) {
		return 0, false
	}
	i := int(n)
	return i, float64(i) == n
}
