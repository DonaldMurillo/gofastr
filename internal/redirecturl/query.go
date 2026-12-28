package redirecturl

import (
	"net/url"
	"strings"
)

// CarryQuery appends raw query pairs unless the target already sets their decoded key.
func CarryQuery(target, rawQuery string) string {
	if rawQuery == "" {
		return target
	}
	rest, frag, hasFrag := strings.Cut(target, "#")
	path, own, _ := strings.Cut(rest, "?")
	ownKeys := map[string]bool{}
	pairs := make([]string, 0, 4)
	for pair := range strings.SplitSeq(own, "&") {
		if pair == "" {
			continue
		}
		ownKeys[queryKey(pair)] = true
		pairs = append(pairs, pair)
	}
	for pair := range strings.SplitSeq(rawQuery, "&") {
		if pair == "" || ownKeys[queryKey(pair)] {
			continue
		}
		pairs = append(pairs, pair)
	}
	out := path
	if len(pairs) > 0 {
		out += "?" + strings.Join(pairs, "&")
	}
	if hasFrag {
		out += "#" + frag
	}
	return out
}

func queryKey(pair string) string {
	k, _, _ := strings.Cut(pair, "=")
	if dk, err := url.QueryUnescape(k); err == nil {
		return dk
	}
	return k
}
