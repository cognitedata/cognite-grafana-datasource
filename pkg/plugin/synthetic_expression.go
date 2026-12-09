package plugin

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	maxSyntheticExpressionBytes = 32 << 10
	maxSyntheticExpressionDepth = 64
	maxSyntheticVariableName    = 32
)

var syntheticVariableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func reservedSyntheticName(name string) bool {
	switch name {
	case "sin", "cos", "ln", "sqrt", "exp", "abs", "pow", "round", "on_error", "max", "min", "avg", "sum", "map", "pi":
		return true
	}
	return false
}

// Variable definitions have additional editor constraints (length and uniqueness)
// that do not apply when parsing a reference in an expression.
func validateSyntheticVariableName(name string, otherNames []string) string {
	name = trimJSSpace(name)
	switch {
	case name == "":
		return "Name is required"
	case !syntheticVariableName.MatchString(name):
		return "Use letters, digits and _, not starting with a digit"
	case len(name) > maxSyntheticVariableName:
		return fmt.Sprintf("Names have at most %d characters", maxSyntheticVariableName)
	case reservedSyntheticName(name):
		return fmt.Sprintf("%q is a function name", name)
	case slices.Contains(otherNames, name):
		return "Names must be unique"
	default:
		return ""
	}
}

type syntheticReference struct {
	Name     string
	Template bool
}

// Read one reference at the start of the remaining expression. The caller
// consumes Name verbatim, including any template delimiters.
func readSyntheticReference(input string) (syntheticReference, bool) {
	var prefix, suffix string
	switch {
	case strings.HasPrefix(input, "${"):
		prefix, suffix = "${", "}"
	case strings.HasPrefix(input, "[["):
		prefix, suffix = "[[", "]]"
	case strings.HasPrefix(input, "$"):
		prefix = "$"
	}
	start := len(prefix)
	end := syntheticWordEnd(input, start)
	if end == start {
		return syntheticReference{}, false
	}
	if prefix == "" {
		if input[0] >= '0' && input[0] <= '9' || reservedSyntheticName(input[:end]) {
			return syntheticReference{}, false
		}
	}
	if prefix == "${" {
		if end == len(input) || input[end] != ':' {
			return syntheticReference{}, false
		}
		format := end + 1
		end = syntheticWordEnd(input, format)
		if end == format {
			return syntheticReference{}, false
		}
	}
	if !strings.HasPrefix(input[end:], suffix) {
		return syntheticReference{}, false
	}
	return syntheticReference{Name: input[:end+len(suffix)], Template: prefix != ""}, true
}

func syntheticWordEnd(input string, start int) int {
	for i := start; i < len(input); i++ {
		c := input[i]
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return i
		}
	}
	return len(input)
}

// Check the byte and recursion budgets before descending into functions or map
// literals. Delimiters inside quoted strings are data, including escaped quotes.
func validateSyntheticExpressionBounds(input string) error {
	if len(input) > maxSyntheticExpressionBytes {
		return errors.New("Expression exceeds 32 KiB")
	}
	var closers [maxSyntheticExpressionDepth]byte
	depth := 0
	var quote byte
	for i := 0; i < len(input); i++ {
		c := input[i]
		if quote != 0 {
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		var close byte
		switch c {
		case '\'', '"':
			quote = c
		case '(':
			close = ')'
		case '[':
			close = ']'
		case '{':
			close = '}'
		case ')', ']', '}':
			if depth == 0 || closers[depth-1] != c {
				return fmt.Errorf("Unexpected delimiter %q at byte %d", c, i)
			}
			depth--
		}
		if close != 0 {
			if depth == len(closers) {
				return errors.New("Expression nesting exceeds 64 levels")
			}
			closers[depth] = close
			depth++
		}
	}
	if depth != 0 || quote != 0 {
		return errors.New("Unexpected end of input")
	}
	return nil
}
