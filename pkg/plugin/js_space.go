package plugin

import (
	"strings"
	"unicode"
)

// ECMAScript trim includes BOM and excludes the Unicode NEXT LINE character.
func trimJSSpace(value string) string {
	return strings.TrimFunc(value, isJSSpace)
}

func isJSSpace(r rune) bool {
	return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
}
