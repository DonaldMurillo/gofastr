package mdns

import (
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	// hostTTL is RFC 6762's TTL for records that name a host.
	hostTTL = 120
	// legacyTTL caps the TTL of a reply to a one-shot (non-5353) querier.
	legacyTTL = 10
	// cacheFlush marks a record as the whole set its owner holds.
	cacheFlush = 0x8000
	// unicastResponse is the QU bit of a question's class.
	unicastResponse = 0x8000
)

// records are the address records one reply carries for name.
type records struct {
	name string
	addr []netip.Addr
}

func (r records) of(t dnsmessage.Type) []netip.Addr {
	var out []netip.Addr
	for _, a := range r.addr {
		if (t == dnsmessage.TypeA) == a.Is4() {
			out = append(out, a)
		}
	}
	return out
}

// reply answers query when it asks for name, or returns nil. A legacy
// querier (one not on port 5353) gets its ID and questions back and short
// TTLs without the cache-flush bit, as RFC 6762 section 6.7 asks.
func reply(query []byte, legacy bool, rec records) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response || h.OpCode != 0 {
		return nil
	}
	qs, err := p.AllQuestions()
	if err != nil {
		return nil
	}
	var asked []dnsmessage.Question
	want := map[dnsmessage.Type]bool{}
	for _, q := range qs {
		class := q.Class &^ unicastResponse
		if !sameName(q.Name.String(), rec.name) || (class != dnsmessage.ClassINET && class != dnsmessage.ClassANY) {
			continue
		}
		switch q.Type {
		case dnsmessage.TypeA, dnsmessage.TypeAAAA:
			want[q.Type] = true
		case dnsmessage.TypeALL:
			want[dnsmessage.TypeA], want[dnsmessage.TypeAAAA] = true, true
		default:
			continue
		}
		asked = append(asked, q)
	}
	var answers, extra []netip.Addr
	for _, t := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		if want[t] {
			answers = append(answers, rec.of(t)...)
		} else {
			extra = append(extra, rec.of(t)...)
		}
	}
	if len(answers) == 0 {
		return nil
	}
	hdr := dnsmessage.Header{Response: true, Authoritative: true}
	ttl, class := uint32(hostTTL), dnsmessage.ClassINET|cacheFlush
	if legacy {
		hdr.ID, ttl, class = h.ID, legacyTTL, dnsmessage.ClassINET
	} else {
		asked = nil
	}
	return build(hdr, asked, rec.name, answers, extra, nil, ttl, class)
}

// announcement is the unsolicited response that claims name for addr, or
// with ttl 0 gives it up.
func announcement(rec records, ttl uint32) []byte {
	return build(dnsmessage.Header{Response: true, Authoritative: true}, nil, rec.name, rec.addr, nil, nil, ttl, dnsmessage.ClassINET|cacheFlush)
}

// probe asks whether anyone holds name, proposing addr in the authority
// section (RFC 6762 section 8.1).
func probe(rec records) []byte {
	name, err := dnsmessage.NewName(rec.name)
	if err != nil {
		return nil
	}
	q := []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeALL, Class: dnsmessage.ClassINET | unicastResponse}}
	return build(dnsmessage.Header{}, q, rec.name, nil, nil, rec.addr, hostTTL, dnsmessage.ClassINET)
}

// claims reports whether msg is a response that holds a record for name.
func claims(msg []byte, name string) bool {
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil || !h.Response {
		return false
	}
	if err := p.SkipAllQuestions(); err != nil {
		return false
	}
	sections := []struct {
		header func() (dnsmessage.ResourceHeader, error)
		skip   func() error
	}{{p.AnswerHeader, p.SkipAnswer}, {p.AuthorityHeader, p.SkipAuthority}, {p.AdditionalHeader, p.SkipAdditional}}
	for _, sec := range sections {
		for {
			rh, err := sec.header()
			if err != nil {
				break
			}
			if sameName(rh.Name.String(), name) && (rh.Type == dnsmessage.TypeA || rh.Type == dnsmessage.TypeAAAA) {
				return true
			}
			if err := sec.skip(); err != nil {
				return false
			}
		}
	}
	return false
}

func build(h dnsmessage.Header, qs []dnsmessage.Question, owner string, answers, extra, authority []netip.Addr, ttl uint32, class dnsmessage.Class) []byte {
	name, err := dnsmessage.NewName(owner)
	if err != nil {
		return nil
	}
	b := dnsmessage.NewBuilder(nil, h)
	b.EnableCompression()
	_ = b.StartQuestions()
	for _, q := range qs {
		if err := b.Question(q); err != nil {
			return nil
		}
	}
	sections := []struct {
		start func() error
		addrs []netip.Addr
	}{{b.StartAnswers, answers}, {b.StartAuthorities, authority}, {b.StartAdditionals, extra}}
	for _, s := range sections {
		if err := s.start(); err != nil {
			return nil
		}
		for _, a := range s.addrs {
			if err := addRecord(&b, name, a, ttl, class); err != nil {
				return nil
			}
		}
	}
	msg, err := b.Finish()
	if err != nil {
		return nil
	}
	return msg
}

func addRecord(b *dnsmessage.Builder, name dnsmessage.Name, a netip.Addr, ttl uint32, class dnsmessage.Class) error {
	rh := dnsmessage.ResourceHeader{Name: name, Class: class, TTL: ttl}
	if a.Is4() {
		return b.AResource(rh, dnsmessage.AResource{A: a.As4()})
	}
	return b.AAAAResource(rh, dnsmessage.AAAAResource{AAAA: a.As16()})
}

func sameName(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}
