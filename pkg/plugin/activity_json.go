package plugin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// JavaScript enumerates array-index keys first and keeps other keys in insertion order.
func jsPropertyIndex(key string) uint64 {
	n, err := strconv.ParseUint(key, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != key {
		return math.MaxUint32
	}
	return n
}

func jsPropertyOrder(keys []string) []string {
	keys = slices.Clone(keys)
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(jsPropertyIndex(a), jsPropertyIndex(b)) })
	return keys
}

func activityCellText(value any) string {
	switch value.(type) {
	case *orderedObj, []any:
		b := jsTextBuffer{remaining: math.MaxInt}
		writeActivityJSON(&b, value)
		return b.String()
	default:
		return renderLabelToken("", value, true)
	}
}

// A single buffer holds literals, scalar tokens and structured JSON, so nested
// values cannot allocate an unbounded intermediate label before its size is checked.
type jsTextBuffer struct {
	text      strings.Builder
	remaining int
	exceeded  bool
}

func (b *jsTextBuffer) String() string { return b.text.String() }
func (b *jsTextBuffer) append(s string) {
	if b.exceeded || len(s) > b.remaining {
		b.exceeded = true
		return
	}
	b.remaining -= len(s)
	b.text.WriteString(s)
}

// Write the JSON.stringify representation of values returned by decodeOrderedJSON.
func writeActivityJSON(b *jsTextBuffer, value any) {
	switch v := value.(type) {
	case *orderedObj:
		if len(v.Keys) > b.remaining/4 {
			b.exceeded = true
			return
		}
		keys := jsPropertyOrder(v.Keys)
		b.append("{")
		for i, k := range keys {
			if b.exceeded {
				return
			}
			if i > 0 {
				b.append(",")
			}
			writeActivityJSON(b, k)
			b.append(":")
			writeActivityJSON(b, v.Values[k])
		}
		b.append("}")
	case []any:
		b.append("[")
		for i, elem := range v {
			if b.exceeded {
				return
			}
			if i > 0 {
				b.append(",")
			}
			writeActivityJSON(b, elem)
		}
		b.append("]")
	case string:
		b.append("\"")
		for _, r := range v {
			if b.exceeded {
				return
			}
			switch r {
			case '"', '\\':
				b.append("\\")
				b.append(string(r))
			case '\b':
				b.append(`\b`)
			case '\f':
				b.append(`\f`)
			case '\n':
				b.append(`\n`)
			case '\r':
				b.append(`\r`)
			case '\t':
				b.append(`\t`)
			default:
				if r < 0x20 {
					b.append(fmt.Sprintf(`\u%04x`, r))
				} else {
					b.append(string(r))
				}
			}
		}
		b.append("\"")
	case json.Number:
		n, _ := v.Float64()
		if math.IsInf(n, 0) {
			b.append("null")
		} else {
			b.append(renderLabelToken("", n, true))
		}
	default:
		b.append(renderLabelToken("", value, true))
	}
}
