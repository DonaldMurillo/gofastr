package webbotauth

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type sfType uint8

const (
	sfToken sfType = iota
	sfString
	sfBytes
	sfInt
	sfDecimal
	sfBool
)

type sfParams struct{ list []sfParam }

type sfParam struct {
	key string
	val sfItem
}

func (p sfParams) empty() bool { return len(p.list) == 0 }

func (p sfParams) get(key string) (sfItem, bool) {
	for _, pr := range p.list {
		if pr.key == key {
			return pr.val, true
		}
	}
	return sfItem{}, false
}

func (p sfParams) has(key string) bool {
	_, ok := p.get(key)
	return ok
}

func (p *sfParams) set(pr sfParam) {
	for i := range p.list {
		if p.list[i].key == pr.key {
			p.list[i] = pr
			return
		}
	}
	p.list = append(p.list, pr)
}

type sfItem struct {
	typ sfType
	str string // token / string content
	bs  []byte // byte sequence
	i   int64  // integer; bool 0/1; decimal scaled by sfDecScale
	b   bool
	p   sfParams
}

type sfInnerList struct {
	items  []sfItem
	params sfParams
}

type sfMember struct {
	key  string
	item *sfItem      // set when the value is an Item
	list *sfInnerList // set when the value is an Inner List
}

type sfDictionary struct{ members []sfMember }

func (d *sfDictionary) get(key string) *sfMember {
	for i := range d.members {
		if d.members[i].key == key {
			return &d.members[i]
		}
	}
	return nil
}

func (d *sfDictionary) keys() []string {
	out := make([]string, len(d.members))
	for i, m := range d.members {
		out[i] = m.key
	}
	return out
}

func (d *sfDictionary) set(m sfMember) {
	for i := range d.members {
		if d.members[i].key == m.key {
			d.members[i] = m
			return
		}
	}
	d.members = append(d.members, m)
}

var errSF = errors.New("malformed structured field")

type sfParser struct {
	s   string
	pos int
}

func (p *sfParser) eof() bool  { return p.pos >= len(p.s) }
func (p *sfParser) peek() byte { return p.s[p.pos] }

func (p *sfParser) skipOWS() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *sfParser) parseMembers(one func() error) error {
	p.skipOWS()
	if p.eof() {
		return nil
	}
	for {
		if err := one(); err != nil {
			return err
		}
		p.skipOWS()
		if p.eof() {
			return nil
		}
		if p.peek() != ',' {
			return errSF
		}
		p.pos++
		p.skipOWS()
		if p.eof() { // trailing comma
			return errSF
		}
	}
}

func parseSFDictionary(s string) (*sfDictionary, error) {
	p := &sfParser{s: s}
	d := &sfDictionary{}
	err := p.parseMembers(func() error {
		m, err := p.parseMember()
		if err != nil {
			return err
		}
		d.set(*m)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return d, nil
}

func parseSFList(s string) ([]sfMember, error) {
	p := &sfParser{s: s}
	var list []sfMember
	err := p.parseMembers(func() error {
		var m sfMember
		if err := p.parseValue(&m); err != nil {
			return err
		}
		list = append(list, m)
		return nil
	})
	return list, err
}

func (p *sfParser) parseMember() (*sfMember, error) {
	key, err := p.parseKey()
	if err != nil {
		return nil, err
	}
	m := &sfMember{key: key}
	params, err := p.parseParams()
	if err != nil {
		return nil, err
	}
	p.skipOWS() // RFC 9651 allows SP after the key before '='
	if p.eof() || p.peek() != '=' || !params.empty() {
		m.item = &sfItem{typ: sfBool, b: true, p: params}
		return m, nil
	}
	p.pos++
	return m, p.parseValue(m)
}

func (p *sfParser) parseValue(m *sfMember) (err error) {
	if !p.eof() && p.peek() == '(' {
		m.list, err = p.parseInnerList()
	} else {
		m.item, err = p.parseItem()
	}
	return err
}

func parseSFItem(s string) (*sfItem, error) {
	p := &sfParser{s: s}
	p.skipOWS()
	it, err := p.parseItem()
	if err != nil {
		return nil, err
	}
	p.skipOWS()
	if !p.eof() {
		return nil, errSF
	}
	return it, nil
}

func (p *sfParser) parseInnerList() (*sfInnerList, error) {
	il := &sfInnerList{}
	if p.peek() != '(' {
		return nil, errSF
	}
	p.pos++
	for {
		p.skipOWS()
		if p.eof() {
			return nil, errSF
		}
		if p.peek() == ')' {
			p.pos++
			params, err := p.parseParams()
			if err != nil {
				return nil, err
			}
			il.params = params
			return il, nil
		}
		it, err := p.parseItem()
		if err != nil {
			return nil, err
		}
		il.items = append(il.items, *it)
		if p.eof() || (p.peek() != ' ' && p.peek() != ')') {
			return nil, errSF
		}
	}
}

func (p *sfParser) parseItem() (*sfItem, error) {
	it, err := p.parseBareItem()
	if err != nil {
		return nil, err
	}
	params, err := p.parseParams()
	if err != nil {
		return nil, err
	}
	it.p = params
	return it, nil
}

func (p *sfParser) parseBareItem() (*sfItem, error) {
	it := &sfItem{}
	if p.eof() {
		return nil, errSF
	}
	c := p.peek()
	switch {
	case c == '"':
		it.typ = sfString
		s, err := p.parseString()
		if err != nil {
			return nil, err
		}
		it.str = s
	case c == ':':
		it.typ = sfBytes
		b, err := p.parseByteSeq()
		if err != nil {
			return nil, err
		}
		it.bs = b
	case c == '?':
		if err := p.parseBool(it); err != nil {
			return nil, err
		}
	case c == '-' || (c >= '0' && c <= '9'):
		if err := p.parseNumber(it); err != nil {
			return nil, err
		}
	case isAlpha(c) || c == '*':
		it.typ = sfToken
		s, err := p.parseToken()
		if err != nil {
			return nil, err
		}
		it.str = s
	default:
		return nil, errSF
	}
	return it, nil
}

func (p *sfParser) parseBool(it *sfItem) error {
	p.pos++
	if p.eof() || (p.peek() != '0' && p.peek() != '1') {
		return errSF
	}
	it.typ, it.b = sfBool, p.peek() == '1'
	p.pos++
	return nil
}

func (p *sfParser) parseNumber(it *sfItem) error {
	start := p.pos
	if p.peek() == '-' {
		p.pos++
	}
	if p.eof() || !isDigit(p.peek()) {
		return errSF
	}
	for !p.eof() && isDigit(p.peek()) {
		p.pos++
	}
	isDecimal := false
	if !p.eof() && p.peek() == '.' {
		isDecimal = true
		p.pos++
		if p.eof() || !isDigit(p.peek()) {
			return errSF
		}
		for !p.eof() && isDigit(p.peek()) {
			p.pos++
		}
	}
	text := p.s[start:p.pos]
	if isDecimal {
		intPart, frac := text[:strings.IndexByte(text, '.')], text[strings.IndexByte(text, '.')+1:]
		if len(frac) > 3 || len(intPart) > 13 {
			return errSF
		}
		it.typ = sfDecimal
		neg := strings.HasPrefix(intPart, "-")
		whole, err := strconv.ParseInt(strings.TrimPrefix(intPart, "-"), 10, 64)
		if err != nil {
			return errSF
		}
		thousandths, err := strconv.ParseInt((frac + "00")[:3], 10, 64)
		if err != nil {
			return errSF
		}
		it.i = whole*1000 + thousandths
		if neg {
			it.i = -it.i
		}
		return nil
	}
	if len(text) > 16 {
		return errSF
	}
	it.typ = sfInt
	v, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return errSF
	}
	it.i = v
	return nil
}

func (p *sfParser) parseString() (string, error) {
	p.pos++ // opening quote
	var b strings.Builder
	for {
		if p.eof() {
			return "", errSF
		}
		c := p.peek()
		switch {
		case c == '\\':
			p.pos++
			if p.eof() || (p.peek() != '\\' && p.peek() != '"') {
				return "", errSF
			}
			b.WriteByte(p.peek())
			p.pos++
		case c == '"':
			p.pos++
			return b.String(), nil
		case c < 0x20 || c == 0x7f:
			return "", errSF
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
}

func (p *sfParser) parseByteSeq() ([]byte, error) {
	p.pos++ // ':'
	end := strings.IndexByte(p.s[p.pos:], ':')
	if end < 0 {
		return nil, errSF
	}
	enc := p.s[p.pos : p.pos+end]
	p.pos += end + 1
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, errSF
	}
	return b, nil
}

func (p *sfParser) parseToken() (string, error) {
	start := p.pos
	for !p.eof() && (isTChar(p.peek()) || p.peek() == ':' || p.peek() == '/') {
		p.pos++
	}
	if p.pos == start {
		return "", errSF
	}
	return p.s[start:p.pos], nil
}

func (p *sfParser) parseKey() (string, error) {
	start := p.pos
	if p.eof() || (!isLCAlpha(p.peek()) && p.peek() != '*') {
		return "", errSF
	}
	p.pos++
	for !p.eof() && (isLCAlpha(p.peek()) || isDigit(p.peek()) ||
		p.peek() == '_' || p.peek() == '-' || p.peek() == '.' || p.peek() == '*') {
		p.pos++
	}
	return p.s[start:p.pos], nil
}

func (p *sfParser) parseParams() (sfParams, error) {
	var out sfParams
	for {
		if p.eof() || p.peek() != ';' {
			return out, nil
		}
		p.pos++ // consume ';'
		p.skipOWS()
		key, err := p.parseKey()
		if err != nil {
			return sfParams{}, err
		}
		pr := sfParam{key: key, val: sfItem{typ: sfBool, b: true}} // bare => ?1
		if !p.eof() && p.peek() == '=' {
			p.pos++
			it, err := p.parseBareItem()
			if err != nil {
				return sfParams{}, err
			}
			pr.val = *it
		}
		out.set(pr)
	}
}

func isAlpha(c byte) bool   { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isLCAlpha(c byte) bool { return c >= 'a' && c <= 'z' }

func isTChar(c byte) bool {
	if isAlpha(c) || isDigit(c) {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func serializeItem(it sfItem) string {
	var b strings.Builder
	writeItem(&b, it)
	return b.String()
}

func writeItem(b *strings.Builder, it sfItem) {
	switch it.typ {
	case sfToken:
		b.WriteString(it.str)
	case sfString:
		b.WriteByte('"')
		for i := range len(it.str) {
			c := it.str[i]
			if c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte('"')
	case sfBytes:
		b.WriteByte(':')
		b.WriteString(base64.StdEncoding.EncodeToString(it.bs))
		b.WriteByte(':')
	case sfInt:
		b.WriteString(strconv.FormatInt(it.i, 10))
	case sfDecimal:
		neg := it.i < 0
		v := it.i
		if neg {
			v = -v
			b.WriteByte('-')
		}
		frac := strings.TrimRight(fmt.Sprintf("%03d", v%1000), "0")
		if frac == "" {
			frac = "0"
		}
		fmt.Fprintf(b, "%d.%s", v/1000, frac)
	case sfBool:
		if it.b {
			b.WriteString("?1")
		} else {
			b.WriteString("?0")
		}
	}
	writeParams(b, it.p)
}

func writeParams(b *strings.Builder, p sfParams) {
	for _, pr := range p.list {
		b.WriteByte(';')
		b.WriteString(pr.key)
		if pr.val.typ != sfBool || !pr.val.b { // omit "=?1" for bare params
			b.WriteByte('=')
			writeItem(b, pr.val)
		}
	}
}

func serializeList(items []sfItem) string {
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		writeItem(&b, it)
	}
	return b.String()
}

func serializeSFList(list []sfMember) (string, error) {
	out := make([]string, len(list))
	for i := range list {
		s, err := serializeMemberValue(&list[i])
		if err != nil {
			return "", err
		}
		out[i] = s
	}
	return strings.Join(out, ", "), nil
}

func serializeInnerList(il sfInnerList) string {
	var b strings.Builder
	b.WriteByte('(')
	for i, it := range il.items {
		if i > 0 {
			b.WriteByte(' ')
		}
		writeItem(&b, it)
	}
	b.WriteByte(')')
	writeParams(&b, il.params)
	return b.String()
}

func serializeMemberValue(m *sfMember) (string, error) {
	if m.item != nil {
		return serializeItem(*m.item), nil
	}
	if m.list != nil {
		return serializeInnerList(*m.list), nil
	}
	return "", errSF
}
