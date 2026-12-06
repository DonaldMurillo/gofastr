package mdns

import (
	"cmp"
	"errors"
	"net/netip"
	"slices"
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

// reply answers query when it asks for name, or returns nil. unicast is
// true when the querier asked for a unicast answer: a legacy querier (one
// not on port 5353), which gets its ID and questions back and short TTLs
// without the cache-flush bit (RFC 6762 section 6.7), or a query whose
// questions all set the QU bit (section 5.4).
func reply(query []byte, legacy bool, rec records) (msg []byte, unicast bool) {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response || h.OpCode != 0 {
		return nil, false
	}
	qs, err := p.AllQuestions()
	if err != nil {
		return nil, false
	}
	want, qu := ours(qs, rec.name)
	answers, extra := split(rec, want)
	if len(answers) == 0 {
		return nil, false
	}
	hdr := dnsmessage.Header{Response: true, Authoritative: true}
	if legacy {
		hdr.ID = h.ID
		return build(hdr, qs, rec.name, answers, extra, nil, legacyTTL, dnsmessage.ClassINET), true
	}
	return build(hdr, nil, rec.name, answers, extra, nil, hostTTL, dnsmessage.ClassINET|cacheFlush), qu
}

// ours is the address types the questions ask of name, and whether every
// such question sets the QU bit.
func ours(qs []dnsmessage.Question, name string) (want map[dnsmessage.Type]bool, qu bool) {
	want = map[dnsmessage.Type]bool{}
	qu = true
	for _, q := range qs {
		class := q.Class &^ unicastResponse
		if !sameName(q.Name.String(), name) || (class != dnsmessage.ClassINET && class != dnsmessage.ClassANY) {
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
		qu = qu && q.Class&unicastResponse != 0
	}
	return want, qu && len(want) > 0
}

// split puts the asked-for address types in answers and the rest in the
// additional section.
func split(rec records, want map[dnsmessage.Type]bool) (answers, extra []netip.Addr) {
	for _, t := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		if want[t] {
			answers = append(answers, rec.of(t)...)
		} else {
			extra = append(extra, rec.of(t)...)
		}
	}
	return answers, extra
}

// announcement is the unsolicited response that claims name for addr, or
// with ttl 0 gives it up.
func announcement(rec records, ttl uint32) []byte {
	return build(dnsmessage.Header{Response: true, Authoritative: true}, nil, rec.name, rec.addr, nil, nil, ttl, dnsmessage.ClassINET|cacheFlush)
}

// probe asks whether anyone holds name, proposing addr in the authority
// section (RFC 6762 section 8.1). It leaves the QU bit clear, so a device
// that holds the name answers by multicast: a unicast answer to port 5353
// can be handed to the OS's responder on the same port and never reach
// this one.
func probe(rec records) []byte {
	name, err := dnsmessage.NewName(rec.name)
	if err != nil {
		return nil
	}
	q := []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeALL, Class: dnsmessage.ClassINET}}
	return build(dnsmessage.Header{}, q, rec.name, nil, nil, rec.addr, hostTTL, dnsmessage.ClassINET)
}

// heard is what one message says about a name's addresses.
type heard struct {
	response bool
	// claimed are the addresses a response gives the name, in any section.
	claimed []netip.Addr
	// proposed are the addresses a probe proposes for the name in its
	// authority section.
	proposed []netip.Addr
}

// hear reads what msg says about name; ok is false when it does not parse.
func hear(msg []byte, name string) (h heard, ok bool) {
	var p dnsmessage.Parser
	hdr, err := p.Start(msg)
	if err != nil || p.SkipAllQuestions() != nil {
		return heard{}, false
	}
	h.response = hdr.Response
	sections := []struct {
		header    func() (dnsmessage.ResourceHeader, error)
		skip      func() error
		authority bool
	}{{p.AnswerHeader, p.SkipAnswer, false}, {p.AuthorityHeader, p.SkipAuthority, true}, {p.AdditionalHeader, p.SkipAdditional, false}}
	for _, sec := range sections {
		addrs, ok := sectionAddrs(&p, sec.header, sec.skip, name)
		if !ok {
			return h, false
		}
		if h.response {
			h.claimed = append(h.claimed, addrs...)
		} else if sec.authority {
			h.proposed = addrs
		}
	}
	return h, true
}

// sectionAddrs reads one section's A and AAAA records for name, leaving
// out TTL 0 goodbyes, which give a name up; ok is false when a record does
// not parse.
func sectionAddrs(p *dnsmessage.Parser, header func() (dnsmessage.ResourceHeader, error), skip func() error, name string) (out []netip.Addr, ok bool) {
	for {
		rh, err := header()
		if err != nil {
			return out, errors.Is(err, dnsmessage.ErrSectionDone)
		}
		if !sameName(rh.Name.String(), name) || (rh.Type != dnsmessage.TypeA && rh.Type != dnsmessage.TypeAAAA) {
			if skip() != nil {
				return out, false
			}
			continue
		}
		a, err := addrBody(p, rh.Type)
		if err != nil {
			return out, false
		}
		if rh.TTL > 0 {
			out = append(out, a)
		}
	}
}

func addrBody(p *dnsmessage.Parser, t dnsmessage.Type) (netip.Addr, error) {
	if t == dnsmessage.TypeA {
		r, err := p.AResource()
		return netip.AddrFrom4(r.A), err
	}
	r, err := p.AAAAResource()
	return netip.AddrFrom16(r.AAAA).Unmap(), err
}

// rank compares two probes' proposals for one name the way RFC 6762
// section 8.2 breaks a tie: each sorted, A before AAAA and then by
// address bytes, the first difference decides and a list that runs out
// first is the lower. Below zero, ours loses.
func rank(ours, theirs []netip.Addr) int {
	a := slices.SortedFunc(slices.Values(ours), netip.Addr.Compare)
	b := slices.SortedFunc(slices.Values(theirs), netip.Addr.Compare)
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := a[i].Compare(b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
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
