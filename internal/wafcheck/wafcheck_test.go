package wafcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const rule = `SecRule ARGS "@rx foo" "id:10001,phase:2,deny,status:403"`

var withRuleSet = []string{"SecRuleEngine On", "Include @crs-setup-conf", "Include @owasp_crs/*.conf"}

// The expected results are those of both WAF builds in Envoy 1.40, except where
// a case says otherwise.
func TestCheck_Accepts(t *testing.T) {
	for name, directives := range map[string][]string{
		"rule":              {rule},
		"comment":           {"# why", rule},
		"continued lines":   {`SecRule ARGS "@rx foo" \`, `    "id:10002,phase:2,\`, `    deny,status:403"`},
		"chain":             {`SecRule ARGS:a "@streq 1" "id:10003,phase:2,deny,chain"`, `SecRule ARGS:b "@streq 2"`},
		"audit log":         {"SecAuditEngine On", "SecAuditLogType Serial", "SecAuditLog /dev/stdout", "SecAuditLogFormat JSON"},
		"debug log":         {"SecDebugLog /dev/stdout", rule},
		"debug level":       {"SecDebugLogLevel 3"},
		"data set":          {"SecDataset d `\na\nb\n`", `SecRule ARGS "@pmFromDataset d" "id:10004,phase:2,deny"`},
		"recommended file":  {"Include @recommended-conf"},
		"change own rule":   {rule, `SecRuleUpdateTargetById 10001 "!ARGS:x"`},
		"reuse removed ID":  append(withRuleSet[:3:3], "SecRuleRemoveById 942100", `SecRule ARGS "@rx foo" "id:942100,phase:2,deny"`),
		"id in a pattern":   {rule, `SecRule ARGS "@rx ,id:10001" "id:10005,phase:2,deny"`},
		"change older rule": append(withRuleSet[:3:3], `SecRuleUpdateTargetById 920341 "!ARGS:x"`),
		"unknown rule ID":   {"SecRuleRemoveById 999"},
		"exclude from rule": append(withRuleSet[:3:3], `SecRuleUpdateTargetById 942100 "!ARGS:comment"`, "SecRuleRemoveById 942110"),
	} {
		t.Run(name, func(t *testing.T) { assert.NoError(t, Check(directives)) })
	}
}

func TestCheck_Refuses(t *testing.T) {
	for name, tc := range map[string]struct {
		directives []string
		want       string
	}{
		"unknown directive": {[]string{"SecRuleThatDoesNotExist On"}, `unknown directive "secrulethatdoesnotexist"`},
		"bad regex":         {[]string{`SecRule ARGS "@rx (foo" "id:1,phase:2,deny"`}, "missing closing )"},
		"bad action":        {[]string{`SecRule ARGS "@rx foo" "id:1,phase:2,denyy"`}, `invalid action "denyy"`},
		"same ID twice":     {[]string{rule, rule}, "duplicated rule id 10001"},
		"ID of the rules":   {append(withRuleSet[:3:3], `SecRule ARGS "@rx foo" "id:942100,phase:2,deny"`), "duplicated rule id 942100"},
		"file on server":    {[]string{"Include /etc/passwd"}, "failed to readfile"},
		"missing data file": {[]string{`SecRule ARGS "@pmFromFile nope.data" "id:1,phase:2,deny"`}, "open nope.data"},
		"program":           {[]string{`SecRule ARGS "@inspectFile /bin/sh" "id:1,phase:2,deny"`}, "not available in the WAF"},
		"change no rule":    {[]string{`SecRuleUpdateTargetById 999 "!ARGS:x"`}, "rule 999 not found"},
		"change newer rule": {append(withRuleSet[:3:3], `SecRuleUpdateTargetById 934200 "!ARGS:x"`), "rule 934200 not found"},
		"change removed":    {append(withRuleSet[:3:3], "SecRuleRemoveById 942100-942200", `SecRuleUpdateActionById 942100 "pass"`), "rule 942100 not found"},
		"ID of older rule":  {append(withRuleSet[:3:3], `SecRule ARGS "@rx foo" "id:920341,phase:2,deny"`), "duplicated rule id 920341"},
		"only in 0.6.0":     {[]string{"SecAuditLogFormat OCSF"}, "SecAuditLogFormat OCSF is not available"},
		"newer action":      {[]string{`SecRule ARGS "@rx foo" "id:1,phase:2,deny,accuracy:8"`}, "not available in the WAF"},
		"audit log server":  {[]string{"SecAuditLogType HTTPS", "SecAuditLog https://example.com/"}, "not available in the WAF"},
		"only in newer":     {[]string{"SecRequestBodyJsonDepthLimit 10"}, "not available in the WAF"},
	} {
		t.Run(name, func(t *testing.T) { assert.ErrorContains(t, Check(tc.directives), tc.want) })
	}
}

// fileTricks would write to DIR in an unprotected Coraza.
var fileTricks = []string{
	"SecDebugLog DIR/x",
	"secDEBUGlog DIR/x",
	"SecDebug\\\nLog DIR/x",
	"SecDebug\\\n# comment\nLog DIR/x",
	"SecDebug\\\n\nLog DIR/x",
	"SecRuleEngine On\\\n\nSecDebugLog DIR/x",
	"SecRule ARGS \"@rx \\\n#\" \"id:1,deny\"\nSecDebugLog DIR/x",
	"SecDataset d `\na\n`\nSecDebugLog DIR/x",
	"SecDataset d `\na\n`\\\nSecDebugLog DIR/x",
	"SecMarker `\nSecDebugLog DIR/x\n`",
	"SecUploadDir DIR",
	"SecAuditEngine On\nSecAuditLog DIR/x",
	"SecAuditEngine On\nSecAuditLogType Concurrent\nSecAuditLog DIR/x",
}

func TestCheck_WritesNoFiles(t *testing.T) {
	for _, text := range fileTricks {
		dir := t.TempDir()
		_ = Check([]string{strings.ReplaceAll(text, "DIR", dir)})
		assertEmpty(t, dir, text)
	}
}

func FuzzCheck_WritesNoFiles(f *testing.F) {
	for _, text := range fileTricks {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		dir := t.TempDir()
		_ = Check([]string{strings.ReplaceAll(text, "DIR", dir)})
		assertEmpty(t, dir, text)
	})
}

func assertEmpty(t *testing.T, dir, text string) {
	t.Helper()
	files, err := os.ReadDir(filepath.Clean(dir))
	require.NoError(t, err)
	assert.Empty(t, files, "%q wrote a file", text)
}
