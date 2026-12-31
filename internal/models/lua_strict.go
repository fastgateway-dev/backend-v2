// Detection of the Lua globals Envoy Gateway 1.10 rejects.

package models

import "strings"

// luaBannedGlobals are the globals Envoy Gateway 1.10 refuses in a Lua script.
var luaBannedGlobals = map[string]bool{
	"getfenv":  true,
	"setfenv":  true,
	"newproxy": true,
	"module":   true,
}

// LuaBannedGlobal returns the first banned global the script refers to.
// Comments and string literals are ignored, as are fields and methods
// (t.module, obj:newproxy) and longer names that merely contain a banned one.
// It is a single-pass tokenizer, not a Lua parser.
func LuaBannedGlobal(script string) (name string, found bool) {
	// member is true when the last token was a field or method accessor, so
	// the next identifier names a member rather than a global.
	member := false
	for i := 0; i < len(script); {
		c := script[i]
		switch {
		case strings.IndexByte(" \t\n\v\f\r", c) >= 0:
			i++
		case strings.HasPrefix(script[i:], "--"):
			// A comment counts as whitespace: member is left as it is.
			if end, ok := skipLuaLongBracket(script, i+2); ok {
				i = end
			} else if nl := strings.IndexAny(script[i:], "\r\n"); nl >= 0 {
				i += nl
			} else {
				i = len(script)
			}
		case c == '"' || c == '\'':
			i = skipLuaQuoted(script, i)
			member = false
		case c == '[':
			if end, ok := skipLuaLongBracket(script, i); ok {
				i = end
			} else {
				i++
			}
			member = false
		case isLuaNameStart(c):
			start := i
			for i < len(script) && isLuaNameByte(script[i]) {
				i++
			}
			if word := script[start:i]; !member && luaBannedGlobals[word] {
				return word, true
			}
			member = false
		case isLuaDigit(c):
			// Consume the whole numeral so its letters (0xff, 1e5) are not
			// read as names.
			for i < len(script) && (isLuaNameByte(script[i]) || script[i] == '.') {
				i++
			}
			member = false
		case c == '.' || c == ':':
			// Only a single '.' or ':' accesses a member; '..' concatenates,
			// '...' is varargs and '::' delimits a label.
			n := 1
			for i+n < len(script) && script[i+n] == c {
				n++
			}
			member = n == 1
			i += n
		default:
			member = false
			i++
		}
	}
	return "", false
}

// skipLuaLongBracket reports whether a long bracket ([[, [=[, ...) opens at i
// and, if so, returns the index just past its matching close. An unterminated
// bracket runs to the end of the script.
func skipLuaLongBracket(script string, i int) (end int, ok bool) {
	if i >= len(script) || script[i] != '[' {
		return 0, false
	}
	j := i + 1
	for j < len(script) && script[j] == '=' {
		j++
	}
	if j >= len(script) || script[j] != '[' {
		return 0, false
	}
	closing := "]" + script[i+1:j] + "]"
	n := strings.Index(script[j+1:], closing)
	if n < 0 {
		return len(script), true
	}
	return j + 1 + n + len(closing), true
}

// skipLuaQuoted returns the index just past the quoted string opening at i,
// honouring backslash escapes. An unterminated string runs to the end of the
// script.
func skipLuaQuoted(script string, i int) int {
	quote := script[i]
	for j := i + 1; j < len(script); j++ {
		switch script[j] {
		case '\\':
			j++
		case quote:
			return j + 1
		}
	}
	return len(script)
}

func isLuaDigit(c byte) bool { return c >= '0' && c <= '9' }

func isLuaNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isLuaNameByte(c byte) bool { return isLuaNameStart(c) || isLuaDigit(c) }
