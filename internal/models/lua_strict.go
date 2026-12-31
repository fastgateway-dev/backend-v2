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

// LuaBannedGlobal returns the first banned global the script refers to. Only
// the global is banned, so these are ignored: comments and string literals,
// fields and methods (t.module, obj:newproxy), table-constructor keys
// ({ module = 1 }), longer names that merely contain a banned one, and names
// the script declares itself (local, parameter or for variable).
//
// It works on tokens, not a parse tree, and tracks no scopes: a name declared
// anywhere is allowed everywhere. Envoy Gateway still checks at deploy.
func LuaBannedGlobal(script string) (name string, found bool) {
	tokens := tokenizeLua(script)
	declared := luaDeclaredNames(tokens)

	var open []string // unclosed brackets, innermost last
	prev := ""
	for i, t := range tokens {
		switch t.text {
		case "(", "[", "{":
			open = append(open, t.text)
		case ")", "]", "}":
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
		if t.isName && luaBannedGlobals[t.text] && !declared[t.text] {
			member := prev == "." || prev == ":"
			tableKey := len(open) > 0 && open[len(open)-1] == "{" &&
				(prev == "{" || prev == "," || prev == ";") &&
				luaTokenText(tokens, i+1) == "="
			if !member && !tableKey {
				return t.text, true
			}
		}
		prev = t.text
	}
	return "", false
}

// luaDeclaredNames collects every name the script declares with local, as a
// function parameter or as a for variable.
func luaDeclaredNames(tokens []luaToken) map[string]bool {
	declared := map[string]bool{}
	// declareList records "a, b <const>, c" starting at tokens[i].
	declareList := func(i int) {
		for i < len(tokens) && tokens[i].isName {
			declared[tokens[i].text] = true
			i++
			if luaTokenText(tokens, i) == "<" { // attribute: <const>, <close>
				i += 3
			}
			if luaTokenText(tokens, i) != "," {
				return
			}
			i++
		}
	}
	for i, t := range tokens {
		switch t.text {
		case "local":
			if luaTokenText(tokens, i+1) != "function" {
				declareList(i + 1)
			} else if i+2 < len(tokens) && tokens[i+2].isName {
				declared[tokens[i+2].text] = true
			}
		case "for":
			declareList(i + 1)
		case "function":
			// Skip the optional function name (a, a.b, a:b).
			j := i + 1
			for j < len(tokens) && (tokens[j].isName || tokens[j].text == "." || tokens[j].text == ":") {
				j++
			}
			if luaTokenText(tokens, j) != "(" {
				continue
			}
			for j++; j < len(tokens) && tokens[j].text != ")"; j++ {
				if tokens[j].isName {
					declared[tokens[j].text] = true
				}
			}
		}
	}
	return declared
}

// luaToken is a name, keyword or punctuation mark. A string or numeric literal
// is kept as an empty token so that it still separates its neighbours.
type luaToken struct {
	text   string
	isName bool
}

func luaTokenText(tokens []luaToken, i int) string {
	if i < len(tokens) {
		return tokens[i].text
	}
	return ""
}

// tokenizeLua splits a script into tokens, dropping whitespace and comments.
func tokenizeLua(script string) []luaToken {
	var tokens []luaToken
	for i := 0; i < len(script); {
		c := script[i]
		switch {
		case strings.IndexByte(" \t\n\v\f\r", c) >= 0:
			i++
		case strings.HasPrefix(script[i:], "--"):
			if end, ok := skipLuaLongBracket(script, i+2); ok {
				i = end
			} else if nl := strings.IndexAny(script[i:], "\r\n"); nl >= 0 {
				i += nl
			} else {
				i = len(script)
			}
		case c == '"' || c == '\'':
			i = skipLuaQuoted(script, i)
			tokens = append(tokens, luaToken{})
		case c == '[':
			if end, ok := skipLuaLongBracket(script, i); ok {
				i = end
				tokens = append(tokens, luaToken{})
			} else {
				i++
				tokens = append(tokens, luaToken{text: "["})
			}
		case isLuaNameStart(c):
			start := i
			for i < len(script) && isLuaNameByte(script[i]) {
				i++
			}
			tokens = append(tokens, luaToken{text: script[start:i], isName: true})
		case isLuaDigit(c):
			// Consume the whole numeral so its letters (0xff, 1e5) are not
			// read as names.
			for i < len(script) && (isLuaNameByte(script[i]) || script[i] == '.') {
				i++
			}
			tokens = append(tokens, luaToken{})
		default:
			// Runs of '.' and ':' stay together: only a single one accesses a
			// member ('..' concatenates, '::' delimits a label). Comparison
			// operators stay together so that only assignment reads as "=".
			n := 1
			switch {
			case c == '.' || c == ':':
				for i+n < len(script) && script[i+n] == c {
					n++
				}
			case strings.IndexByte("=~<>", c) >= 0 && i+1 < len(script) && script[i+1] == '=':
				n = 2
			}
			tokens = append(tokens, luaToken{text: script[i : i+n]})
			i += n
		}
	}
	return tokens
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
