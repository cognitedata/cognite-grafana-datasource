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
		args = append(args, composeSyntheticLiteral(list))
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

// Map calls retain the JSON spelling of strings, including lone surrogates.
func composeSyntheticLiteral(value any) string {
	switch v := value.(type) {
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = composeSyntheticLiteral(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		return "{}"
	case []syntheticFilterPair:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = item.Path + item.Filter + composeSyntheticLiteral(item.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case json.RawMessage:
		return string(v)
	case float64:
		return literalNumber(v)
	case bool:
		return strconv.FormatBool(v)
	case string:
		return strconv.Quote(v)
	default:
		return "null"
	}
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
// The two Nearley entry points resolve this ambiguity in opposite orders.
// At a comma, filter.ne prefers an array and expression.ne prefers a token.
// At the end of a collection, each grammar makes the opposite choice.
func (p syntheticParser) nestedLiteral(token string) bool {
	if !strings.HasPrefix(token, "[[") {
		return false
	}
	p.pos += len(token)
	if p.spaced(",") != p.filter {
		return false
	}
	inner := token[2 : len(token)-2]
	return inner == "true" || inner == "false" || inner == "null" || syntheticNumber.FindString(inner) == inner
}

// Probe the enclosing object without advancing the actual regex cursor.
// A trailing backslash is legal when the quote ends a property value.
func (p syntheticParser) endsRegexPair() bool {
	p.pos++
	if p.pos == len(p.input) {
		return p.filter
	}
	if p.spaced("}") {
		return (p.filter && p.pos == len(p.input)) || p.spaced("]") || p.spaced(",") || p.spaced("}")
	}
	if !p.comma() {
		return false
	}
	_, _, ok := p.pairHeader()
	return ok
}

func (p *syntheticParser) literal(depth syntheticExpressionDepth, op string) (any, error) {
	regex := op == "=~" || op == "!~"
	if ref, ok := readSyntheticReference(p.input[p.pos:]); ok && ref.Template && (regex || !p.nestedLiteral(ref.Name)) {
		p.pos += len(ref.Name)
		return ref.Name, nil
	}
	if p.pos < len(p.input) && (p.input[p.pos] == '\'' || p.input[p.pos] == '"') {
		quoted, err := p.quoted(regex)
		if err != nil {
			return nil, err
		}
		if !p.filter {
			return json.RawMessage(quoted), nil
		}
		var decoded string
		err = json.Unmarshal([]byte(quoted), &decoded)
		return decoded, err
	}
	if !regex {
		if p.spaced("[") {
			return p.collection(depth, false)
		}
		if op != "^=" {
			if n, ok := p.number(); ok {
				return n, nil
			}
		}
		if op == "=" || op == "!=" {
			if p.spaced("{") {
				return p.collection(depth, true)
			}
			switch {
			case p.take("true"):
				return true, nil
			case p.take("false"):
				return false, nil
			case p.take("null"):
				return nil, nil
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

// common.ne accepts both a literal backslash and a decoded Unicode escape
// in a regex. Nearley reverses the order of these alternatives for each
// following UTF-16 unit. The two entry grammars start in opposite orders.
// Stop at the next ambiguous escape so consecutive lookaheads stay linear.
func (p syntheticParser) keepRegexEscape(quote byte) bool {
	odd := false
	for p.pos < len(p.input) {
		if p.take("\\") {
			if _, ok := p.unicodeEscape(); ok {
				return !odd
			}
			if p.pos < len(p.input) && p.input[p.pos] == quote {
				if !p.embedded[p.pos] && p.endsRegexPair() {
					return odd == p.filter
				}
				return !odd
			}
			odd = !odd
			continue
		}
		if p.input[p.pos] == quote || p.input[p.pos] == '\n' {
			break
		}
		r, n := utf8.DecodeRuneInString(p.input[p.pos:])
		if r <= 0xffff {
			odd = !odd
		}
		p.pos += n
	}
	return odd == p.filter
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
				if regex && p.keepRegexEscape(quote) {
					out.WriteString(`\\`)
					out.WriteString(p.input[p.pos-5 : p.pos])
					continue
				}
				r := rune(u)
				if utf16.IsSurrogate(r) {
					saved := p.pos
					if !regex && p.take("\\") {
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
				if next == quote && !p.embedded[p.pos] && p.endsRegexPair() {
					p.alternatives = append(p.alternatives, p.pos)
				} else if next == quote {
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
