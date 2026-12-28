package mapparam

import "time"

func TTL[T ~int64 | ~int](m map[string]T) time.Duration {
	n := m["ttl"]
	_ = n
	return time.Duration(int64(m["ttl"])) * time.Second // want `time\.Duration\(m\["ttl"\]\) \* time\.Second with no upper bound`
}
