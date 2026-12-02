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

func activityCellText(value any) string {
	switch value.(type) {
	case *orderedObj, []any:
		var b strings.Builder
		writeActivityJSON(&b, value)
		return b.String()
	default:
		return renderLabelToken("", value, true)
	}
}

// Write the JSON.stringify representation of values returned by decodeOrderedJSON.
func writeActivityJSON(b *strings.Builder, value any) {
	switch v := value.(type) {
	case *orderedObj:
		keys := slices.Clone(v.Keys)
		slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(jsPropertyIndex(a), jsPropertyIndex(b)) })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeActivityJSON(b, k)
			b.WriteByte(':')
			writeActivityJSON(b, v.Values[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, elem := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeActivityJSON(b, elem)
		}
		b.WriteByte(']')
	case string:
		b.WriteByte('"')
		for _, r := range v {
			switch r {
			case '"', '\\':
				b.WriteByte('\\')
				b.WriteRune(r)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if r < 0x20 {
					fmt.Fprintf(b, `\u%04x`, r)
				} else {
					b.WriteRune(r)
				}
			}
		}
		b.WriteByte('"')
	case json.Number:
		n, _ := v.Float64()
		if math.IsInf(n, 0) {
			b.WriteString("null")
		} else {
			b.WriteString(renderLabelToken("", n, true))
		}
	default:
		b.WriteString(renderLabelToken("", value, true))
	}
}
