package responsestatus

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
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
		if i, ok := integralNumber(n); ok {
			return i, nil
		}
	case float64:
		if i, ok := integralFloat(n); ok {
			return i, nil
		}
	}
	return 0, fmt.Errorf("expected int, got %T", v)
}

func integralNumber(n json.Number) (int, bool) {
	s := string(n)
	if !json.Valid([]byte(s)) {
		return 0, false
	}
	if i, err := strconv.Atoi(s); err == nil {
		return i, true
	}
	f, err := n.Float64()
	i, ok := integralFloat(f)
	if err != nil || !ok {
		return 0, false
	}
	if i == 0 {
		if end := strings.IndexAny(s, "eE"); end >= 0 {
			s = s[:end]
		}
		return 0, strings.Trim(s, "-0.") == ""
	}
	var exact big.Rat
	_, ok = exact.SetString(s)
	return i, ok && exact.IsInt()
}

func integralFloat(n float64) (int, bool) {
	if !(n >= math.MinInt32 && n <= math.MaxInt32) {
		return 0, false
	}
	i := int(n)
	return i, float64(i) == n
}
