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
		{`x = newproxy(true)`, "newproxy"},
		{`module = 1`, "module"},
		{`local x = 1 module = 1`, "module"},
		{"local x\nmodule = 1", "module"},
		{`local t = {} module = 1`, "module"},
		{`local t = { module }`, "module"},
		{`local t = { a == 1, module == 2 }`, "module"},
		{`local t = { f = function() module("x") end }`, "module"},
		{`function module() end`, "module"},
		{`local function f(a) end getfenv(a)`, "getfenv"},
		{`for k in pairs(t) do setfenv(k, {}) end`, "setfenv"},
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
		// Locals, parameters and loop variables shadow the global.
		`local module = {} module.x = 1 return module`,
		`local module, x = 1, 2 print(module)`,
		`local x, module = 1, 2 print(module)`,
		`local module <const> = {} return module`,
		`local x <const>, module = 1, 2 return module`,
		`local function module() end module()`,
		`function f(module) return module end`,
		`local function f(a, module) return module end`,
		`function t.a:b(module) return module end`,
		`local f = function(..., module) return module end`,
		`for module in pairs(t) do print(module) end`,
		`for k, module in pairs(t) do print(module) end`,
		`for module = 1, 10 do print(module) end`,
		`module("x") local module`,
		// Table-constructor keys.
		`local t = { module = 1 }`,
		`local t = { a = 1, module = 2 }`,
		`local t = { a = 1; module = 2 }`,
		"local t = {\n  -- c\n  module\n  = 2 }",
		`local t = { f(1, 2), module = { getfenv = 3 } }`,
	}
	for _, script := range allowed {
		name, found := LuaBannedGlobal(script)
		assert.False(t, found, "script %q reported %q", script, name)
		assert.Empty(t, name, "script %q", script)
	}
}
