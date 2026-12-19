package expr

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

type node interface {
	eval(scope Scope, env *Env) (any, error)
}

type literalNode struct{ value any }
type identNode struct{ name string }
type memberNode struct {
	target node
	field  string
}
type indexNode struct{ target, index node }
type callNode struct {
	name string
	args []node
}
type unaryNode struct {
	op   string
	expr node
}
type binaryNode struct {
	op          string
	left, right node
}
type listNode struct{ items []node }

const maxDepth = 256

const maxNodes = 10_000

type parser struct {
	tokens []token
	pos    int
	depth  int
	nodes  int
}

func (p *parser) count() error {
	p.nodes++
	if p.nodes > maxNodes {
		return fmt.Errorf("expr: expression too large (limit %d nodes)", maxNodes)
	}
	return nil
}

func (p *parser) enter() error {
	p.depth++
	if p.depth > maxDepth {
		return fmt.Errorf("expr: expression nested too deeply (limit %d)", maxDepth)
	}
	return nil
}

func (p *parser) leave() { p.depth-- }

func (p *parser) peek() token {
	if p.pos >= len(p.tokens) {
		return token{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *parser) advance() token {
	t := p.peek()
	p.pos++
	return t
}

func (p *parser) eat(kind tokenKind, value string) bool {
	t := p.peek()
	if t.kind != kind {
		return false
	}
	if value != "" && t.value != value {
		return false
	}
	p.pos++
	return true
}

func (p *parser) expectPunct(v string) error {
	t := p.peek()
	if t.kind != tokPunct || t.value != v {
		return fmt.Errorf("expr: expected %q at %d, got %q", v, t.pos, t.value)
	}
	p.pos++
	return nil
}

func (p *parser) parseExpr() (node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	return p.parseOr()
}

func (p *parser) parseBinary(next func() (node, error), ops ...string) (node, error) {
	left, err := next()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind != tokPunct || !slices.Contains(ops, t.value) {
			return left, nil
		}
		p.advance()
		right, err := next()
		if err != nil {
			return nil, err
		}
		if err := p.count(); err != nil {
			return nil, err
		}
		left = &binaryNode{op: t.value, left: left, right: right}
	}
}

func (p *parser) parseOr() (node, error) {
	return p.parseBinary(p.parseAnd, "||")
}

func (p *parser) parseAnd() (node, error) {
	return p.parseBinary(p.parseComp, "&&")
}

func (p *parser) parseComp() (node, error) {
	left, err := p.parseAdd()
	if err != nil {
		return nil, err
	}
	t := p.peek()
	if t.kind == tokPunct {
		switch t.value {
		case "==", "!=", "<", ">", "<=", ">=":
			p.advance()
			right, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			if err := p.count(); err != nil {
				return nil, err
			}
			return &binaryNode{op: t.value, left: left, right: right}, nil
		}
	}
	return left, nil
}

func (p *parser) parseAdd() (node, error) {
	return p.parseBinary(p.parseMul, "+", "-")
}

func (p *parser) parseMul() (node, error) {
	return p.parseBinary(p.parseUnary, "*", "/", "%")
}

func (p *parser) parseUnary() (node, error) {
	t := p.peek()
	if t.kind == tokPunct && (t.value == "!" || t.value == "-" || t.value == "+") {
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer p.leave()
		p.advance()
		next := p.peek()
		if t.value == "-" && next.kind == tokNumber && strings.TrimLeft(next.value, "0") == "9223372036854775808" {
			p.advance()
			if err := p.count(); err != nil {
				return nil, err
			}
			return &literalNode{value: int64(math.MinInt64)}, nil
		}
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if err := p.count(); err != nil {
			return nil, err
		}
		return &unaryNode{op: t.value, expr: inner}, nil
	}
	return p.parsePostfix()
}

func (p *parser) parsePostfix() (node, error) {
	primary, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind != tokPunct {
			return primary, nil
		}
		switch t.value {
		case ".":
			primary, err = p.parseMember(primary, t.pos)
		case "[":
			primary, err = p.parseIndex(primary)
		case "(":
			primary, err = p.parseCall(primary, t.pos)
		default:
			return primary, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (p *parser) parseMember(target node, dotPos int) (node, error) {
	p.advance()
	id := p.peek()
	if id.kind != tokIdent {
		return nil, fmt.Errorf("expr: expected identifier after '.' at %d", dotPos)
	}
	p.advance()
	if err := p.count(); err != nil {
		return nil, err
	}
	return &memberNode{target: target, field: id.value}, nil
}

func (p *parser) parseIndex(target node) (node, error) {
	p.advance()
	idx, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if err := p.expectPunct("]"); err != nil {
		return nil, err
	}
	if err := p.count(); err != nil {
		return nil, err
	}
	return &indexNode{target: target, index: idx}, nil
}

func (p *parser) parseCall(target node, lparenPos int) (node, error) {
	id, ok := target.(*identNode)
	if !ok {
		return nil, fmt.Errorf("expr: cannot call non-identifier at %d", lparenPos)
	}
	p.advance()
	args, err := p.parseArgList(")")
	if err != nil {
		return nil, err
	}
	if err := p.count(); err != nil {
		return nil, err
	}
	return &callNode{name: id.name, args: args}, nil
}

func (p *parser) parseArgList(closer string) ([]node, error) {
	var args []node
	if p.peek().kind == tokPunct && p.peek().value == closer {
		p.advance()
		return args, nil
	}
	for {
		arg, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
		t := p.peek()
		if t.kind == tokPunct && t.value == "," {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectPunct(closer); err != nil {
		return nil, err
	}
	return args, nil
}

func (p *parser) parsePrimary() (node, error) {
	if err := p.count(); err != nil {
		return nil, err
	}
	t := p.peek()
	switch t.kind {
	case tokNumber:
		p.advance()
		v, err := parseNumber(t.value)
		if err != nil {
			return nil, fmt.Errorf("expr: bad number %q: %w", t.value, err)
		}
		return &literalNode{value: v}, nil
	case tokString:
		p.advance()
		return &literalNode{value: t.value}, nil
	case tokIdent:
		switch t.value {
		case "true":
			p.advance()
			return &literalNode{value: true}, nil
		case "false":
			p.advance()
			return &literalNode{value: false}, nil
		case "null":
			p.advance()
			return &literalNode{value: nil}, nil
		}
		p.advance()
		return &identNode{name: t.value}, nil
	case tokPunct:
		switch t.value {
		case "(":
			p.advance()
			inner, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			return inner, nil
		case "[":
			p.advance()
			items, err := p.parseArgList("]")
			if err != nil {
				return nil, err
			}
			return &listNode{items: items}, nil
		}
	}
	return nil, fmt.Errorf("expr: unexpected token %q at %d", t.value, t.pos)
}
