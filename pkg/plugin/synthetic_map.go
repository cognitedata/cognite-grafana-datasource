package plugin

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// map's literal arguments are composed once, as in the frontend. Variable
// substitution only visits the expression in its first argument.
func (p *syntheticParser) mapArguments(depth syntheticExpressionDepth) ([]string, error) {
	args := make([]string, 0, 3)
	for range 2 {
		if !p.take(",") || !p.spaced("[") {
			return nil, p.syntax()
		}
		list, err := p.collection(depth, false)
		if err != nil {
			return nil, err
		}
		args = append(args, list)
	}
	if !p.comma() {
		return nil, p.syntax()
	}
	n, ok := p.number()
	if !ok {
		return nil, p.syntax()
	}
	return append(args, literalNumber(n)), nil
}

func literalNumber(n float64) string {
	if math.IsInf(n, 0) {
		return "null"
	} // JSON.stringify on map values
	return syntheticNumberText(n)
}

// Bracketed values and property-pair objects share the comma/closing rules
// of src/parser/dms/pairs.ne.
func (p *syntheticParser) collection(depth syntheticExpressionDepth, object bool) (string, error) {
	child, err := depth.descend()
	if err != nil {
		return "", err
	}
	open, close := "[", "]"
	if object {
		open, close = "{", "}"
	}
	if p.spaced(close) {
		return open + close, nil
	}
	var out strings.Builder
	out.WriteString(open)
	for {
		var value string
		if object {
			value, err = p.pair(child)
		} else {
			value, err = p.literal(child, "=")
		}
		if err != nil {
			return "", err
		}
		out.WriteString(value)
		if !p.comma() {
			break
		}
		out.WriteString(", ")
	}
	if !p.spaced(close) {
		return "", p.syntax()
	}
	out.WriteString(close)
	return out.String(), nil
}

func (p *syntheticParser) pair(depth syntheticExpressionDepth) (string, error) {
	path, op, ok := p.pairHeader()
	if !ok {
		return "", p.syntax()
	}
	value, err := p.literal(depth, op)
	return path + op + value, err
}

func (p *syntheticParser) pairHeader() (string, string, bool) {
	start := p.pos
	for {
		end := syntheticWordEnd(p.input, p.pos)
		if end == p.pos {
			return "", "", false
		}
		p.pos = end
		if !p.take(".") {
			break
		}
	}
	path := p.input[start:p.pos]
	p.space()
	for _, op := range []string{"!=", "=~", "!~", "^=", ">=", "<=", "=", "<", ">"} {
		if p.take(op) {
			p.space()
			return path, op, true
		}
	}
	return "", "", false
}

// A double-bracket token can also be two arrays enclosing a primitive.
// Nearley selects the array interpretation at the end of a collection and
// the template interpretation before a comma. Regex operands only allow strings.
func (p syntheticParser) nestedLiteral(token string) bool {
	if !strings.HasPrefix(token, "[[") {
		return false
	}
	p.pos += len(token)
	if p.spaced(",") {
		return false
	}
	inner := token[2 : len(token)-2]
	return inner == "true" || inner == "false" || inner == "null" || syntheticNumber.FindString(inner) == inner
}

// Probe the enclosing object without advancing the actual regex cursor.
// A trailing backslash is legal when the quote ends a property value.
func (p syntheticParser) endsRegexPair() bool {
	p.pos++
	if p.spaced("}") {
		return p.spaced("]") || p.spaced(",") || p.spaced("}")
	}
	if !p.comma() {
		return false
	}
	_, _, ok := p.pairHeader()
	return ok
}

func (p *syntheticParser) literal(depth syntheticExpressionDepth, op string) (string, error) {
	regex := op == "=~" || op == "!~"
	if ref, ok := readSyntheticReference(p.input[p.pos:]); ok && ref.Template && (regex || !p.nestedLiteral(ref.Name)) {
		p.pos += len(ref.Name)
		return strconv.Quote(ref.Name), nil
	}
	if p.pos < len(p.input) && (p.input[p.pos] == '\'' || p.input[p.pos] == '"') {
		return p.quoted(regex)
	}
	if !regex {
		if p.spaced("[") {
			return p.collection(depth, false)
		}
		if op != "^=" {
			if n, ok := p.number(); ok {
				return literalNumber(n), nil
			}
		}
		if op == "=" || op == "!=" {
			if p.spaced("{") {
				return p.collection(depth, true)
			}
			for _, v := range []string{"true", "false", "null"} {
				if p.take(v) {
					return v, nil
				}
			}
		}
	}
	return "", p.syntax()
}

func (p *syntheticParser) unicodeEscape() (uint16, bool) {
	if p.pos+5 > len(p.input) || p.input[p.pos] != 'u' {
		return 0, false
	}
	raw := p.input[p.pos+1 : p.pos+5]
	n, err := strconv.ParseUint(raw, 16, 16)
	if err != nil {
		return 0, false
	}
	p.pos += 5
	return uint16(n), true
}

// Return the JSON.stringify spelling directly so isolated UTF-16 surrogates
// survive a round trip even though Go strings normally contain UTF-8.
func (p *syntheticParser) quoted(regex bool) (string, error) {
	quote := p.input[p.pos]
	p.pos++
	var out strings.Builder
	out.WriteByte('"')
	for p.pos < len(p.input) {
		c := p.input[p.pos]
		p.pos++
		switch c {
		case quote:
			out.WriteByte('"')
			return out.String(), nil
		case '\n':
			return "", p.syntax()
		case '\\':
			if p.pos == len(p.input) {
				return "", p.syntax()
			}
			if u, ok := p.unicodeEscape(); ok {
				r := rune(u)
				if utf16.IsSurrogate(r) {
					saved := p.pos
					if p.take("\\") {
						if low, ok := p.unicodeEscape(); ok {
							r = utf16.DecodeRune(r, rune(low))
						}
					}
					if r == utf8.RuneError || utf16.IsSurrogate(r) {
						p.pos = saved
						out.WriteString(`\u`)
						out.WriteString(strings.ToLower(p.input[saved-4 : saved]))
						continue
					}
				}
				writeSyntheticStringRune(&out, r)
				continue
			}
			next := p.input[p.pos]
			if regex {
				out.WriteString(`\\`)
				if next == quote && !p.endsRegexPair() {
					p.pos++
					writeSyntheticStringRune(&out, rune(next))
				}
				continue
			}
			p.pos++
			switch next {
			case '\'':
				if quote != '\'' {
					return "", p.syntax()
				}
				out.WriteByte(next)
			case '/', '"', '\\':
				writeSyntheticStringRune(&out, rune(next))
			case 'b', 'f', 'n', 'r', 't':
				out.WriteByte('\\')
				out.WriteByte(next)
			default:
				return "", p.syntax()
			}
		default:
			if c >= utf8.RuneSelf {
				r, n := utf8.DecodeRuneInString(p.input[p.pos-1:])
				p.pos += n - 1
				out.WriteRune(r)
			} else {
				writeSyntheticStringRune(&out, rune(c))
			}
		}
	}
	return "", p.syntax()
}

func writeSyntheticStringRune(out *strings.Builder, r rune) {
	switch {
	case r == '"' || r == '\\':
		out.WriteByte('\\')
		out.WriteRune(r)
	case r < 0x20:
		b, _ := json.Marshal(string(r))
		out.Write(b[1 : len(b)-1])
	default:
		out.WriteRune(r)
	}
}
