package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLuaBannedGlobal(t *testing.T) {
	banned := []struct{ script, name string }{
		{`getfenv(1)`, "getfenv"},
		{`setfenv(f, {})`, "setfenv"},
		{`newproxy(true)`, "newproxy"},
		{`module("x")`, "module"},
		{`local f = getfenv`, "getfenv"},
		{`local s = "a" .. getfenv(1)`, "getfenv"},
		{`f(...) print(..., module)`, "module"},
		{"-- comment\nmodule('x')", "module"},
		{"--[[ c ]] setfenv(f, {})", "setfenv"},
		{"--[==[ ]] still comment ]==] newproxy()", "newproxy"},
		{`local s = "a\"b" module("x")`, "module"},
		{`local s = 'a\\' module("x")`, "module"},
		{`local s = [=[ ]] ]=] getfenv(1)`, "getfenv"},
		{`local x = t[a[1]] getfenv(1)`, "getfenv"},
		{`local x = 5 - -1 getfenv(1)`, "getfenv"},
	}
	for _, tc := range banned {
		name, found := LuaBannedGlobal(tc.script)
		assert.True(t, found, "script %q", tc.script)
		assert.Equal(t, tc.name, name, "script %q", tc.script)
	}

	allowed := []string{
		``,
		`function envoy_on_request(h) h:headers():add("a", "b") end`,
		`-- getfenv in a comment`,
		`--[[ module ]]`,
		"--[[\n module \n]]",
		`--[==[ ]] module ]==]`,
		`local s = "setfenv"`,
		`local s = 'newproxy'`,
		`local s = "a\"module"`,
		"local s = \"a\\\nmodule\"",
		`local s = [[ module ]]`,
		`local s = [==[ ]] module ]==]`,
		`--[[ unterminated module`,
		`local s = [[ unterminated module`,
		`local module_name = 1`,
		`local my_module, getfenv2, _setfenv = 1, 2, 3`,
		`t.module = 2`,
		`t . module = 2`,
		"t.\n-- c\nmodule = 2",
		`obj:newproxy()`,
	}
	for _, script := range allowed {
		name, found := LuaBannedGlobal(script)
		assert.False(t, found, "script %q reported %q", script, name)
		assert.Empty(t, name, "script %q", script)
	}
}
