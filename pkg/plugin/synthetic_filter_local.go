package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/dlclark/regexp2/v2"
)

type syntheticLocalPredicate struct {
	path    string
	exclude map[string]bool
	pattern func() (*regexp2.Regexp, error)
	negate  bool
}

type syntheticFilterPlan struct {
	Server map[string]any
	Local  []syntheticLocalPredicate
}

// Match the editor's undefinedFilterVariable check after interpolation.
// Quoted dollar signs are literal. Grafana resolves its own $__ variables.
var syntheticQuotedText = regexp.MustCompile(`'(?:\\.|[^'\\])*(?:'|$)|"(?:\\.|[^"\\])*(?:"|$)`)
var syntheticDashboardToken = regexp.MustCompile(`\$\{?(\w+)|\[\[(\w+)\]\]`)

func undefinedSyntheticVariable(input string) string {
	unquoted := syntheticQuotedText.ReplaceAllString(input, "")
	for _, token := range syntheticDashboardToken.FindAllStringSubmatch(unquoted, -1) {
		if !strings.HasPrefix(token[1]+token[2], "__") {
			return token[0]
		}
	}
	return ""
}

// Compile each regex once, on its first evaluation against a present value.
func planSyntheticFilter(name, input string, view View, def *orderedViewDef) (*syntheticFilterPlan, error) {
	if err := validateSyntheticExpressionSize(input); err != nil {
		return nil, err
	}
	if token := undefinedSyntheticVariable(input); token != "" {
		return nil, fmt.Errorf("Variable %s: dashboard variable %s is not defined.", name, token)
	}
	pairs, err := parseSyntheticFilter(input)
	if err != nil {
		return nil, fmt.Errorf("Variable %s: %w", name, err)
	}
	groups := splitSyntheticFilters(pairs)
	if len(groups.Synthetic) > 0 {
		names := make([]string, len(groups.Synthetic))
		for i, pair := range groups.Synthetic {
			names[i] = pair.Path
		}
		return nil, fmt.Errorf("Variable %s: a filter can't set %s. Use the variable's row and the Data points settings instead.", name, strings.Join(names, ", "))
	}
	plan := &syntheticFilterPlan{}
	for _, pair := range groups.Local {
		predicate := syntheticLocalPredicate{path: pair.Path}
		if pair.Filter == "!=" {
			values, ok := pair.Value.([]any)
			if !ok {
				values = []any{pair.Value}
			}
			predicate.exclude = make(map[string]bool, len(values))
			for _, value := range values {
				switch value.(type) {
				case []any, []syntheticFilterPair, map[string]any:
					return nil, fmt.Errorf("Variable %s: %q is a nested value and can't be compared with an instance.", name, pair.Path)
				}
				predicate.exclude[syntheticLocalText(value)] = true
			}
		} else {
			pattern := pair.Value.(string)
			predicate.pattern = sync.OnceValues(func() (*regexp2.Regexp, error) {
				re, err := regexp2.Compile("^(?:"+syntheticRegexPattern(pattern)+")$", regexp2.ECMAScript)
				if err != nil {
					return nil, fmt.Errorf("Variable %s: invalid regular expression for %q: %w", name, pair.Path, err)
				}
				re.MatchTimeout = 100 * time.Millisecond
				return re, nil
			})
			predicate.negate = pair.Filter == "!~"
		}
		plan.Local = append(plan.Local, predicate)
	}
	plan.Server, err = buildSyntheticFilter(view, def, groups.Server)
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// The frontend uses RegExp without the Unicode flag. Both pattern literals
// and input must therefore use UTF-16 code units for astral characters.
func syntheticRegexPattern(pattern string) string {
	var b strings.Builder
	for _, r := range pattern {
		if r <= 0xffff {
			b.WriteRune(r)
			continue
		}
		hi, lo := utf16.EncodeRune(r)
		fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
	}
	return b.String()
}

func syntheticLocalText(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case json.Number:
		return modelNumberText(v)
	case float64:
		return syntheticNumberText(v)
	case string:
		return v
	case *orderedObj, map[string]any, instanceProperties:
		return "[object Object]"
	default:
		return fmt.Sprint(value)
	}
}

// Array.toString joins recursively, leaving null elements empty. Charge
// separators and elements against one budget throughout the traversal.
func writeSyntheticLocalText(out *jsTextBuffer, value any) {
	items, ok := value.([]any)
	if !ok {
		out.append(syntheticLocalText(value))
		return
	}
	for i, item := range items {
		if i > 0 {
			out.append(",")
		}
		if out.exceeded {
			return
		}
		if item != nil {
			writeSyntheticLocalText(out, item)
		}
		if out.exceeded {
			return
		}
	}
}

// JavaScript string indexing returns a single UTF-16 unit, which may be
// an isolated surrogate. Keep the unit intact for regex matching.
type syntheticStringUnit uint16

func syntheticStringProperty(s, key string) any {
	index, err := strconv.Atoi(key)
	if key != "length" && (err != nil || index < 0 || strconv.Itoa(index) != key) {
		return nil
	}
	length := 0
	for _, r := range s {
		if r > 0xffff {
			if key != "length" && (index == length || index == length+1) {
				hi, lo := utf16.EncodeRune(r)
				if index == length {
					return syntheticStringUnit(hi)
				}
				return syntheticStringUnit(lo)
			}
			length += 2
		} else {
			if key != "length" && index == length {
				return string(r)
			}
			length++
		}
	}
	if key == "length" {
		return length
	}
	return nil
}

func syntheticLocalValue(instance map[string]any, path string) any {
	// Like lodash.get, prefer an exact property over traversing a dotted path.
	if value, ok := instance[path]; ok {
		return value
	}
	var value any = instance
	for _, key := range strings.Split(path, ".") {
		switch v := value.(type) {
		case string:
			value = syntheticStringProperty(v, key)
			continue
		case syntheticStringUnit:
			switch key {
			case "length":
				value = 1
			case "0":
			default:
				return nil
			}
			continue
		case []any:
			if key == "length" {
				value = len(v)
				continue
			}
		}
		value, _ = resolveTimeSeriesLabelPath(value, key)
		if value == nil {
			return nil
		}
	}
	return value
}

func (plan *syntheticFilterPlan) matches(ctx context.Context, instance map[string]any) (bool, error) {
	remaining := 32 << 20 // Bound aggregate text processed for one candidate.
	for _, predicate := range plan.Local {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		value := syntheticLocalValue(instance, predicate.path)
		if value == nil {
			if predicate.exclude == nil && !predicate.negate {
				return false, nil
			}
			continue
		}
		unit, isolated := value.(syntheticStringUnit)
		var text string
		if isolated {
			// No valid UTF-8 exclusion string equals a lone surrogate.
			if predicate.exclude != nil {
				continue
			}
		} else {
			out := jsTextBuffer{remaining: min(remaining, maxQueryPayloadBytes)}
			writeSyntheticLocalText(&out, value)
			if out.exceeded {
				return false, errors.New("Synthetic filter input exceeds the size limit")
			}
			text = out.String()
			remaining -= len(text)
		}
		if predicate.exclude != nil {
			if predicate.exclude[text] {
				return false, nil
			}
			continue
		}
		re, err := predicate.pattern()
		if err != nil {
			return false, err
		}
		units := syntheticCodeUnits(text)
		if isolated {
			units = []rune{rune(unit)}
		}
		matched, err := re.MatchRunes(units)
		if err != nil {
			return false, fmt.Errorf("Regular expression for %q exceeded its matching limits", predicate.path)
		}
		if matched == predicate.negate {
			return false, nil
		}
	}
	return true, nil
}

func syntheticCodeUnits(text string) []rune {
	units := make([]rune, 0, len(text))
	for _, r := range text {
		if r <= 0xffff {
			units = append(units, r)
		} else {
			hi, lo := utf16.EncodeRune(r)
			units = append(units, hi, lo)
		}
	}
	return units
}
