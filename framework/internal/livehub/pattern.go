package livehub

import (
	"fmt"
	"net/url"
	"strings"
)

// Bounds on channel patterns and the addresses they make.
const (
	MaxAddr        = 256 // bytes of one channel address
	maxPatternSegs = 16
)

// seg is one segment of a channel pattern: a literal, or a parameter
// when param is set.
type seg struct{ lit, param string }

// parsePattern reads "project/{project_id}": slash-separated segments,
// each a literal of URL-unreserved characters or one {name} parameter;
// no empty segment and no parameter twice.
func parsePattern(pattern string) ([]seg, error) {
	if pattern == "" || len(pattern) > MaxAddr {
		return nil, fmt.Errorf("live: channel pattern %q must be 1 to %d bytes", pattern, MaxAddr)
	}
	parts := strings.Split(pattern, "/")
	if len(parts) > maxPatternSegs {
		return nil, fmt.Errorf("live: channel pattern %q has more than %d segments", pattern, maxPatternSegs)
	}
	segs := make([]seg, len(parts))
	seen := map[string]bool{}
	for i, p := range parts {
		if name, ok := strings.CutPrefix(p, "{"); ok {
			name, ok = strings.CutSuffix(name, "}")
			if !ok || !validName(name) || seen[name] {
				return nil, fmt.Errorf("live: channel pattern %q: segment %q must be {name} of letters, digits and _, each name once", pattern, p)
			}
			seen[name] = true
			segs[i] = seg{param: name}
			continue
		}
		if p == "" || p == "." || p == ".." || !unreserved(p) {
			return nil, fmt.Errorf("live: channel pattern %q: literal segment %q must be letters, digits, - . _ or ~", pattern, p)
		}
		segs[i] = seg{lit: p}
	}
	return segs, nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func unreserved(s string) bool {
	for _, r := range s {
		if !(r == '-' || r == '.' || r == '_' || r == '~' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// overlaps reports whether some address matches both a and b: the same
// number of segments, and at each one a parameter or equal literals.
func overlaps(a, b []seg) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].param == "" && b[i].param == "" && a[i].lit != b[i].lit {
			return false
		}
	}
	return true
}

// params lists the pattern's parameter names in order.
func patternParams(segs []seg) []string {
	var out []string
	for _, s := range segs {
		if s.param != "" {
			out = append(out, s.param)
		}
	}
	return out
}

// address fills the pattern with p, each value percent-encoded as one
// path segment. A missing parameter is an error naming it.
func address(c *ChannelSpec, p map[string]string) (string, error) {
	var b strings.Builder
	for i, s := range c.segs {
		if i > 0 {
			b.WriteByte('/')
		}
		if s.param == "" {
			b.WriteString(s.lit)
			continue
		}
		v, ok := p[s.param]
		if !ok {
			return "", fmt.Errorf("live: channel %s needs param %q", c.Pattern, s.param)
		}
		b.WriteString(url.PathEscape(v))
	}
	if b.Len() > MaxAddr {
		return "", fmt.Errorf("live: an address of channel %s is longer than %d bytes", c.Pattern, MaxAddr)
	}
	return b.String(), nil
}

// liveAddress is address, refusing the empty address a pattern whose
// only param is "" makes: no page can join it.
func liveAddress(c *ChannelSpec, p map[string]string) (string, error) {
	addr, err := address(c, p)
	if err == nil && addr == "" {
		err = fmt.Errorf("live: channel %s at those params is the empty address, which no page can join", c.Pattern)
	}
	return addr, err
}

// match reads addr against c's pattern: its params when every literal
// matches and every value is in the one encoding address writes.
func (c *ChannelSpec) match(addr string) (map[string]string, bool) {
	parts := strings.Split(addr, "/")
	if len(parts) != len(c.segs) {
		return nil, false
	}
	var p map[string]string
	for i, s := range c.segs {
		if s.param == "" {
			if parts[i] != s.lit {
				return nil, false
			}
			continue
		}
		v, err := url.PathUnescape(parts[i])
		if err != nil || url.PathEscape(v) != parts[i] {
			return nil, false
		}
		if p == nil {
			p = make(map[string]string, len(c.params))
		}
		p[s.param] = v
	}
	if p == nil {
		p = map[string]string{}
	}
	return p, true
}
