package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// An expression is a flat sequence of references, constants, operators and
// calls. Parentheses remain calls so composition preserves the user's grouping.
type syntheticTerm struct {
	reference syntheticReference
	text      string          // constant or spaced operator
	call      string          // empty for grouping
	args      []syntheticExpr // non-nil for a call
	mapArgs   []string        // canonical literal arguments following map's target
}
type syntheticExpr []syntheticTerm

func (e syntheticExpr) compose(replace func(syntheticTerm) (string, bool)) string {
	var out strings.Builder
	e.writeTo(&out, replace, false)
	return out.String()
}

func (e syntheticExpr) writeTo(out *strings.Builder, replace func(syntheticTerm) (string, bool), expandSums bool) {
	for _, term := range e {
		if replace != nil {
			if s, ok := replace(term); ok {
				out.WriteString(s)
				continue
			}
		}
		switch {
		case term.args != nil:
			// CDF has no sum function. Write nested additions into the same
			// builder instead of allocating a string at each level.
			call, separator := term.call, ", "
			if expandSums && call == "sum" {
				call, separator = "", " + "
			}
			out.WriteString(call)
			out.WriteByte('(')
			for i, arg := range term.args {
				if i > 0 {
					out.WriteString(separator)
				}
				arg.writeTo(out, replace, expandSums)
			}
			for _, arg := range term.mapArgs {
				out.WriteString(", ")
				out.WriteString(arg)
			}
			out.WriteByte(')')
		case term.reference.Name != "":
			out.WriteString(term.reference.Name)
		default:
			out.WriteString(term.text)
		}
	}
}

type syntheticParser struct {
	input  string
	pos    int
	filter bool
	// Positions at which a regex quote could instead be part of the pattern.
	alternatives []int
	embedded     map[int]bool
}

func parseSyntheticExpression(input string) (syntheticExpr, error) {
	return parseSyntheticInput(input, false, func(p *syntheticParser) (syntheticExpr, error) { return p.expression(0) })
}

// A regex backslash can stand alone or escape the following quote. Prefer
// closing at a pair boundary, then try the embedded quote if the remaining
// grammar fails. Bound retries independently of nesting and input size.
func parseSyntheticInput[T any](input string, filter bool, parse func(*syntheticParser) (T, error)) (T, error) {
	var zero T
	if err := validateSyntheticExpressionSize(input); err != nil {
		return zero, err
	}
	p := syntheticParser{input: trimJSSpace(input), filter: filter}
	var firstErr error
	const maxRetries = 32
	for attempt := 0; attempt <= maxRetries; attempt++ {
		p.pos = 0
		p.alternatives = p.alternatives[:0]
		result, err := parse(&p)
		if err == nil && p.pos == len(p.input) {
			return result, nil
		}
		if firstErr == nil {
			if err == nil {
				err = p.syntax()
			}
			firstErr = err
		}
		if len(p.alternatives) == 0 {
			break
		}
		pos := p.alternatives[len(p.alternatives)-1]
		if p.embedded == nil {
			p.embedded = make(map[int]bool)
		}
		for later := range p.embedded {
			if later > pos {
				delete(p.embedded, later)
			}
		}
		p.embedded[pos] = true
	}
	return zero, firstErr
}

func (p *syntheticParser) syntax() error {
	title := "Syntax error"
	if p.pos == len(p.input) {
		title = "Unexpected end of input"
	}
	// Grafana's parser reports offsets in UTF-16 code units.
	offset := 0
	for _, r := range p.input[:p.pos] {
		offset++
		if r > 0xffff {
			offset++
		}
	}
	return fmt.Errorf("Parser: %s:\n%s\n%s^", title, p.input, strings.Repeat(" ", offset))
}

func (p *syntheticParser) take(s string) bool {
	if !strings.HasPrefix(p.input[p.pos:], s) {
		return false
	}
	p.pos += len(s)
	return true
}

func (p *syntheticParser) space() {
	for p.pos < len(p.input) {
		r, n := utf8.DecodeRuneInString(p.input[p.pos:])
		if !isJSSpace(r) {
			return
		}
		p.pos += n
	}
}

// Leading whitespace is part of the delimiter production. Restore the cursor
// on a miss so the caller can enforce adjacent delimiters where required.
func (p *syntheticParser) spaced(s string) bool {
	start := p.pos
	p.space()
	if p.take(s) {
		return true
	}
	p.pos = start
	return false
}

func (p *syntheticParser) comma() bool {
	if !p.spaced(",") {
		return false
	}
	p.space()
	return true
}

var syntheticNumber = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?`)

func (p *syntheticParser) number() (float64, bool) {
	raw := syntheticNumber.FindString(p.input[p.pos:])
	if raw == "" {
		return 0, false
	}
	n, _ := strconv.ParseFloat(raw, 64) // Nearley's jsonfloat uses JavaScript parseFloat.
	p.pos += len(raw)
	return n, true
}

func syntheticNumberText(n float64) string {
	if n == 0 {
		return "0"
	}
	if math.IsInf(n, 1) {
		return "Infinity"
	}
	if math.IsInf(n, -1) {
		return "-Infinity"
	}
	b, _ := json.Marshal(n)
	return string(b)
}

func (p *syntheticParser) expression(depth syntheticExpressionDepth) (syntheticExpr, error) {
	var expr syntheticExpr
	for {
		// An adjacent sign belongs to a numeric literal; a separate minus is an operator.
		signedNumber := p.pos+1 < len(p.input) && p.input[p.pos] == '-' && p.input[p.pos+1] >= '0' && p.input[p.pos+1] <= '9'
		if !signedNumber && p.spaced("-") {
			p.space()
			expr = append(expr, syntheticTerm{text: " - "})
		}
		term, err := p.element(depth)
		if err != nil {
			return nil, err
		}
		expr = append(expr, term)
		saved := p.pos
		p.space()
		if p.pos == len(p.input) || !strings.ContainsRune("+-*/", rune(p.input[p.pos])) {
			p.pos = saved
			return expr, nil
		}
		if signedNumber {
			splitSyntheticSign(&expr)
		}
		expr = append(expr, syntheticTerm{text: " " + p.input[p.pos:p.pos+1] + " "})
		p.pos++
		p.space()
	}
}

// The frontend grammar admits a minus as either an operator or a number
// sign. In a continued arithmetic sequence it emits a separate operator.
func splitSyntheticSign(expr *syntheticExpr) {
	i := len(*expr) - 1
	text := strings.TrimPrefix((*expr)[i].text, "-")
	(*expr)[i] = syntheticTerm{text: " - "}
	*expr = append(*expr, syntheticTerm{text: text})
}

func (p *syntheticParser) element(depth syntheticExpressionDepth) (syntheticTerm, error) {
	if ref, ok := readSyntheticReference(p.input[p.pos:]); ok {
		p.pos += len(ref.Name)
		return syntheticTerm{reference: ref}, nil
	}
	if n, ok := p.number(); ok {
		return syntheticTerm{text: syntheticNumberText(n)}, nil
	}
	if p.take("pi(") {
		if !p.spaced(")") {
			return syntheticTerm{}, p.syntax()
		}
		return syntheticTerm{text: "pi()"}, nil
	}
	end := syntheticWordEnd(p.input, p.pos)
	name := p.input[p.pos:end]
	if name != "" && (!reservedSyntheticName(name) || name == "pi") {
		return syntheticTerm{}, p.syntax()
	}
	p.pos = end
	if !p.spaced("(") {
		return syntheticTerm{}, p.syntax()
	}
	child, err := depth.descend()
	if err != nil {
		return syntheticTerm{}, err
	}
	argStart := p.pos
	first, err := p.expression(child)
	if err != nil {
		return syntheticTerm{}, err
	}
	term := syntheticTerm{call: name, args: []syntheticExpr{first}}
	switch name {
	case "map":
		term.mapArgs, err = p.mapArguments(child)
	case "pow", "round", "on_error":
		if !p.comma() {
			return syntheticTerm{}, p.syntax()
		}
		var second syntheticExpr
		second, err = p.expression(child)
		term.args = append(term.args, second)
	case "avg", "sum", "max", "min":
		// The first reduction for a single combining-function argument, and
		// for arguments followed by commas, prefers the unary production.
		for i := 0; ; i++ {
			more := p.comma()
			arg := &term.args[i]
			if (i == 0 || more) && len(*arg) == 1 && p.input[argStart] == '-' {
				splitSyntheticSign(arg)
			}
			if !more {
				break
			}
			argStart = p.pos
			next, err := p.expression(child)
			if err != nil {
				return syntheticTerm{}, err
			}
			term.args = append(term.args, next)
		}
	}
	if err != nil {
		return syntheticTerm{}, err
	}
	if !p.spaced(")") {
		return syntheticTerm{}, p.syntax()
	}
	return term, nil
}
