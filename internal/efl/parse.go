package efl

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on a statement. Longer or deeper text is refused, not truncated.
const (
	MaxBytes  = 256 << 10
	MaxDepth  = 32
	MaxParams = 10000
	MaxLimit  = 1000
	MaxOffset = 10000
)

// SyntaxError is a parse failure at a byte offset of the text.
type SyntaxError struct {
	Offset  int
	Message string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("efl: syntax error at byte %d: %s", e.Offset, e.Message)
}

type tokenKind uint8

const (
	tokEOF     tokenKind = iota
	tokKeyword           // upper-case word
	tokName              // bare or backquoted name
	tokParam             // :n
	tokNumber
	tokSymbol // ( ) , . = != < <= > >=
)

type token struct {
	kind tokenKind
	text string // keyword, unquoted name, digits or symbol
	pos  int
}

// Parse parses one statement. It accepts exactly the grammar in
// docs/adapters/efl.md; trailing text is an error.
func Parse(text string) (*Statement, error) {
	if len(text) > MaxBytes {
		return nil, &SyntaxError{0, fmt.Sprintf("statement is larger than %d bytes", MaxBytes)}
	}
	if !utf8.ValidString(text) {
		return nil, &SyntaxError{0, "statement is not valid UTF-8"}
	}
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	s, err := p.statement()
	if err != nil {
		return nil, err
	}
	return s, nil
}

func lex(s string) ([]token, error) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		start := i
		run := func(ok func(byte) bool) string {
			for i < len(s) && ok(s[i]) {
				i++
			}
			return s[start:i]
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c >= 'A' && c <= 'Z':
			out = append(out, token{tokKeyword, run(func(c byte) bool { return c >= 'A' && c <= 'Z' }), start})
		case isNameStart(c):
			out = append(out, token{tokName, run(func(c byte) bool { return isNameStart(c) || isDigit(c) }), start})
		case isDigit(c):
			out = append(out, token{tokNumber, run(isDigit), start})
		case c == ':':
			i++
			digits := run(isDigit)[1:]
			if digits == "" {
				return nil, &SyntaxError{start, "a parameter is a colon and a number"}
			}
			out = append(out, token{tokParam, digits, start})
		case c == '`':
			name, end, err := lexQuoted(s, start)
			if err != nil {
				return nil, err
			}
			out = append(out, token{tokName, name, start})
			i = end
		case strings.IndexByte("(),.=", c) >= 0:
			i++
			out = append(out, token{tokSymbol, string(c), start})
		case c == '<' || c == '>' || c == '!':
			i++
			if i < len(s) && s[i] == '=' {
				i++
			} else if c == '!' {
				return nil, &SyntaxError{start, "expected !="}
			}
			out = append(out, token{tokSymbol, s[start:i], start})
		default:
			r, _ := utf8.DecodeRuneInString(s[i:])
			return nil, &SyntaxError{start, fmt.Sprintf("unexpected %q; EFL has no literals, bind values as parameters", r)}
		}
	}
	// Words and numbers must be separated: "LIMIT50" and "FINDshop" are
	// mistakes, not two tokens.
	for i := 1; i < len(out); i++ {
		a, b := out[i-1], out[i]
		if a.kind != tokSymbol && b.kind != tokSymbol && !strings.ContainsAny(s[a.pos:b.pos], " \t\n\r") {
			return nil, &SyntaxError{b.pos, "expected a space"}
		}
	}
	return append(out, token{tokEOF, "", len(s)}), nil
}

// lexQuoted reads a backquoted name starting at start. A doubled
// backquote stands for one.
func lexQuoted(s string, start int) (string, int, error) {
	var b strings.Builder
	for i := start + 1; i < len(s); {
		if s[i] == '`' {
			if i+1 < len(s) && s[i+1] == '`' {
				b.WriteByte('`')
				i += 2
				continue
			}
			if b.Len() == 0 {
				return "", 0, &SyntaxError{start, "empty name"}
			}
			return b.String(), i + 1, nil
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if unicode.IsControl(r) {
			return "", 0, &SyntaxError{i, "control character in name"}
		}
		b.WriteRune(r)
		i += n
	}
	return "", 0, &SyntaxError{start, "unterminated name"}
}

type parser struct {
	toks  []token
	i     int
	depth int
}

func (p *parser) peek() token { return p.toks[p.i] }

func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tokEOF {
		p.i++
	}
	return t
}

func (p *parser) is(kind tokenKind, text string) bool {
	t := p.peek()
	return t.kind == kind && t.text == text
}

func (p *parser) accept(kind tokenKind, text string) bool {
	if p.is(kind, text) {
		p.i++
		return true
	}
	return false
}

func (p *parser) fail(want string) error {
	t := p.peek()
	got := "end of statement"
	if t.kind != tokEOF {
		got = strconv.Quote(t.text)
	}
	return &SyntaxError{t.pos, "expected " + want + ", got " + got}
}

// words requires the given keywords in order.
func (p *parser) words(ws ...string) error {
	for _, w := range ws {
		if !p.accept(tokKeyword, w) {
			return p.fail(w)
		}
	}
	return nil
}

func (p *parser) symbol(s string) error {
	if !p.accept(tokSymbol, s) {
		return p.fail(strconv.Quote(s))
	}
	return nil
}

func (p *parser) name() (string, error) {
	if p.peek().kind != tokName {
		return "", p.fail("a name")
	}
	return p.next().text, nil
}

// number reads a number token of the given kind within [lo, hi].
func (p *parser) number(kind tokenKind, what string, lo, hi int) (int, error) {
	t := p.peek()
	if t.kind != kind {
		return 0, p.fail(what)
	}
	n, err := strconv.Atoi(t.text)
	if err != nil || n < lo || n > hi || t.text != strconv.Itoa(n) {
		return 0, &SyntaxError{t.pos, fmt.Sprintf("%s must be %d to %d", what, lo, hi)}
	}
	p.i++
	return n, nil
}

func (p *parser) statement() (*Statement, error) {
	s := &Statement{}
	err := p.words("FIND")
	if err == nil {
		s.Schema, err = p.name()
	}
	if err == nil {
		err = p.symbol(".")
	}
	if err == nil {
		s.Resource, err = p.name()
	}
	if err == nil {
		err = p.words("SHOW")
	}
	if err != nil {
		return nil, err
	}
	for {
		var o Output
		if o.Field, err = p.name(); err != nil {
			return nil, err
		}
		o.As = o.Field
		if p.accept(tokKeyword, "AS") {
			if o.As, err = p.name(); err != nil {
				return nil, err
			}
		}
		s.Show = append(s.Show, o)
		if !p.accept(tokSymbol, ",") {
			break
		}
	}
	if p.accept(tokKeyword, "WHERE") {
		if s.Where, err = p.logic(true); err != nil {
			return nil, err
		}
	}
	if p.accept(tokKeyword, "ORDER") {
		if err := p.words("BY"); err != nil {
			return nil, err
		}
		for {
			k, err := p.key()
			if err != nil {
				return nil, err
			}
			s.OrderBy = append(s.OrderBy, k)
			if !p.accept(tokSymbol, ",") {
				break
			}
		}
	}
	if err := p.words("LIMIT"); err != nil {
		return nil, err
	}
	if s.Limit, err = p.number(tokNumber, "limit", 1, MaxLimit); err != nil {
		return nil, err
	}
	if p.accept(tokKeyword, "OFFSET") {
		if s.Offset, err = p.number(tokNumber, "offset", 0, MaxOffset); err != nil {
			return nil, err
		}
	}
	if p.peek().kind != tokEOF {
		return nil, p.fail("end of statement")
	}
	return s, nil
}

func (p *parser) key() (Key, error) {
	var k Key
	var err error
	if k.Field, err = p.name(); err != nil {
		return k, err
	}
	if p.accept(tokKeyword, "DESC") {
		k.Desc = true
	} else {
		p.accept(tokKeyword, "ASC")
	}
	if p.accept(tokKeyword, "EMPTY") {
		if p.accept(tokKeyword, "FIRST") {
			k.EmptyFirst = true
		} else if err := p.words("LAST"); err != nil {
			return k, err
		}
	}
	return k, nil
}

// logic parses a chain of ORs (or) or of ANDs, which bind tighter.
func (p *parser) logic(or bool) (Cond, error) {
	word, sub := "AND", p.unary
	if or {
		word, sub = "OR", func() (Cond, error) { return p.logic(false) }
	}
	first, err := sub()
	if err != nil {
		return nil, err
	}
	args := []Cond{first}
	for p.accept(tokKeyword, word) {
		c, err := sub()
		if err != nil {
			return nil, err
		}
		args = append(args, c)
	}
	if len(args) == 1 {
		return first, nil
	}
	return &Logic{Or: or, Args: args}, nil
}

func (p *parser) unary() (Cond, error) {
	if p.depth++; p.depth > MaxDepth {
		return nil, &SyntaxError{p.peek().pos, fmt.Sprintf("conditions nest more than %d levels", MaxDepth)}
	}
	defer func() { p.depth-- }()
	if p.accept(tokKeyword, "NOT") {
		c, err := p.unary()
		if err != nil {
			return nil, err
		}
		return &Not{Arg: c}, nil
	}
	if p.accept(tokSymbol, "(") {
		c, err := p.logic(true)
		if err != nil {
			return nil, err
		}
		return c, p.symbol(")")
	}
	return p.test()
}

func (p *parser) test() (Cond, error) {
	f, err := p.name()
	if err != nil {
		return nil, err
	}
	t := &Test{Field: f}
	op := p.next()
	switch {
	case op.kind == tokSymbol && strings.Contains(" = != < <= > >= ", " "+op.text+" "):
		t.Op = TestOp(op.text)
	case op.kind == tokKeyword && op.text == "CONTAINS":
		t.Op = Contains
	case op.kind == tokKeyword && (op.text == "STARTS" || op.text == "ENDS"):
		t.Op = TestOp(op.text + " WITH")
		if err := p.words("WITH"); err != nil {
			return nil, err
		}
	case op.kind == tokKeyword && op.text == "IS":
		t.Op = IsEmpty
		if p.accept(tokKeyword, "NOT") {
			t.Op = IsNotEmpty
		}
		return t, p.words("EMPTY")
	case op.kind == tokKeyword && (op.text == "IN" || op.text == "NOT"):
		t.Op = In
		if op.text == "NOT" {
			t.Op = NotIn
			if err := p.words("IN"); err != nil {
				return nil, err
			}
		}
		if err := p.symbol("("); err != nil {
			return nil, err
		}
		for {
			n, err := p.number(tokParam, "parameter", 1, MaxParams)
			if err != nil {
				return nil, err
			}
			t.Params = append(t.Params, n)
			if !p.accept(tokSymbol, ",") {
				return t, p.symbol(")")
			}
		}
	default:
		return nil, &SyntaxError{op.pos, "expected a comparison after the field " + strconv.Quote(f)}
	}
	n, err := p.number(tokParam, "parameter", 1, MaxParams)
	if err != nil {
		return nil, err
	}
	t.Params = []int{n}
	return t, nil
}
