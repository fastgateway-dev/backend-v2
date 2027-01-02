// Package wafcheck finds WAF directives that the WAF would refuse.
//
// Envoy rejects the update of a whole listener when a WAF can't be configured,
// so one bad directive stops every later change to that Gateway. This package
// parses the directives with Coraza, the engine inside the WAF, before they are
// deployed.
//
// It runs in the FastGateway server on text that users write, so nothing in
// that text may reach the server's files or network: see fileDirectives and
// init.
package wafcheck

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	crs "github.com/corazawaf/coraza-coreruleset/crs/v4"
	"github.com/corazawaf/coraza/v3"
	"github.com/corazawaf/coraza/v3/experimental"
	"github.com/corazawaf/coraza/v3/experimental/plugins"
	"github.com/corazawaf/coraza/v3/experimental/plugins/plugintypes"
)

// fileDirectives open files as soon as they are parsed. The WAF has no file
// system, so they fail there too.
var fileDirectives = map[string]bool{"secdebuglog": true, "secuploaddir": true}

// FastGateway deploys one of two WAF builds, depending on the version of Envoy
// Gateway: one with Coraza 3.3.3 and one with a reduced Coraza 3.9. A directive
// has to work in both, so that a cluster can move from one to the other. The
// lists below are what this package's Coraza 3.9 accepts and one of them does
// not.
var (
	newerDirectives = map[string]bool{
		"secauditlogstoragedir": true, "secrequestbodyjsondepthlimit": true,
		"secresponsebodyjsondepthlimit": true, "secrxprefilter": true,
	}
	newerVariables = []string{
		"ARGUMENTS_LIMIT_REACHED", "MULTIPART_DUPLICATE_PART_HEADER", "MULTIPART_FILENAME_CHARSET",
		"MULTIPART_FILENAME_LANGUAGE", "URI_PARSE_ERROR",
	}
	missingOperators = []string{"ipMatchF", "pmf", "strmatch", "validateSchema", "inspectFile"}
)

var errUnavailable = errors.New("not available in the WAF")

// init replaces the parts of Coraza that write files, open connections or run
// programs. The registry is global, but nothing else in FastGateway uses Coraza.
func init() {
	for _, name := range []string{"serial", "concurrent"} {
		plugins.RegisterAuditLogWriter(name, func() plugintypes.AuditLogWriter { return auditWriter{} })
	}
	for _, name := range []string{"https", "syslog"} {
		plugins.RegisterAuditLogWriter(name, func() plugintypes.AuditLogWriter { return auditWriter{err: errUnavailable} })
	}
	plugins.RegisterAuditLogFormatter("ocsf", nil)
	for _, name := range missingOperators {
		plugins.RegisterOperator(name, func(plugintypes.OperatorOptions) (plugintypes.Operator, error) { return nil, errUnavailable })
	}
	plugins.RegisterAction("accuracy", func() plugintypes.Action { return missingAction{} })
}

// missingAction stands in for an action that one of the WAF builds lacks.
type missingAction struct{}

func (missingAction) Init(plugintypes.RuleMetadata, string) error                     { return errUnavailable }
func (missingAction) Evaluate(plugintypes.RuleMetadata, plugintypes.TransactionState) {}
func (missingAction) Type() plugintypes.ActionType                                    { return plugintypes.ActionTypeMetadata }

// auditWriter stands in for the audit log writers, which open their target.
type auditWriter struct{ err error }

func (w auditWriter) Init(plugintypes.AuditLogConfig) error { return w.err }
func (auditWriter) Write(plugintypes.AuditLog) error        { return nil }
func (auditWriter) Close() error                            { return nil }

var workDir, _ = os.Getwd()

// one keeps the memory in check: every check compiles the whole rule set.
var one sync.Mutex

// Check returns why the WAF would refuse the directives, or nil.
func Check(directives []string) error {
	lines, err := split(strings.Join(directives, "\n"))
	if err != nil {
		return err
	}
	parse := make([]string, 0, len(lines))
	ids := ruleIDs{}
	for _, line := range lines {
		name, args, _ := strings.Cut(line, " ")
		lower := strings.ToLower(name)
		if lower == "secdebuglog" && strings.Trim(strings.TrimSpace(args), `"'`) == "/dev/stdout" {
			continue // Works in the WAF. Nothing to parse, and not for this server's output.
		}
		parse = append(parse, line)
		if err := ids.follow(lower, args); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fileDirectives[lower] || newerDirectives[lower] {
			return fmt.Errorf("%s is %w", name, errUnavailable)
		}
		if lower == "secauditlogformat" && strings.Contains(strings.ToLower(args), "ocsf") {
			return fmt.Errorf("%s OCSF is %w", name, errUnavailable)
		}
		for _, v := range newerVariables {
			if strings.HasPrefix(lower, "secrule") && strings.Contains(strings.ToUpper(args), v) {
				return fmt.Errorf("variable %s is %w", v, errUnavailable)
			}
		}
	}

	one.Lock()
	defer one.Unlock()
	waf, err := coraza.NewWAF(coraza.NewWAFConfig().WithRootFS(rules{}).WithDirectives(strings.Join(parse, "\n")))
	if err != nil {
		// Coraza names the missing file by its path on this server.
		msg := strings.ReplaceAll(err.Error(), workDir+"/", "")
		return errors.New(strings.TrimPrefix(msg, "invalid WAF config from string: "))
	}
	if c, ok := waf.(experimental.WAFCloser); ok {
		_ = c.Close()
	}
	return nil
}

//go:embed ruleids.txt
var ruleIDList string

// ruleIDs is the rules defined so far in either WAF build. The value is false
// for a rule that build 0.6.0 lacks.
//
// Coraza alone can't check these: the builds have different versions of the
// OWASP rules, and only 0.6.0 refuses to change a rule that doesn't exist.
type ruleIDs map[int]bool

// actionID finds the ID in the actions of a rule.
var actionID = regexp.MustCompile(`["',\s]id:'?(\d+)`)

// follow updates the set for one directive, or says why a build would refuse it.
func (ids ruleIDs) follow(directive, args string) error {
	switch directive {
	case "include":
		if !strings.Contains(args, "@owasp_crs") {
			return nil
		}
		for line := range strings.Lines(ruleIDList) {
			id, mark, _ := strings.Cut(strings.TrimSpace(line), " ")
			if n, err := strconv.Atoi(id); err == nil {
				ids[n] = mark == ""
			}
		}
	case "secrule", "secaction":
		all := actionID.FindAllStringSubmatch(args, -1)
		if len(all) == 0 {
			return nil
		}
		n, err := strconv.Atoi(all[len(all)-1][1])
		if err != nil {
			return nil // Coraza reports it.
		}
		if _, taken := ids[n]; taken {
			return fmt.Errorf("duplicated rule id %d", n)
		}
		ids[n] = true
	case "secruleremovebyid":
		for field := range strings.FieldsSeq(args) {
			if from, to, ok := idRange(field); ok {
				maps.DeleteFunc(ids, func(n int, _ bool) bool { return n >= from && n <= to })
			}
		}
	case "secruleupdatetargetbyid", "secruleupdateactionbyid":
		first, _, _ := strings.Cut(args, " ")
		if from, to, ok := idRange(first); ok && from == to && !ids[from] {
			return fmt.Errorf("rule %d not found in WAF build 0.6.0", from)
		}
	}
	return nil
}

// idRange reads "5" or "5-9".
func idRange(s string) (from, to int, ok bool) {
	first, last, isRange := strings.Cut(s, "-")
	if !isRange {
		last = first
	}
	from, err1 := strconv.Atoi(first)
	to, err2 := strconv.Atoi(last)
	return from, to, err1 == nil && err2 == nil
}

// split turns the text into one directive per element, the way Coraza does:
// without comments and with continued lines joined.
//
// Check hands the result to Coraza, and not the text itself. Each element is
// then a complete directive for Coraza too, so the names that Check looks at are
// the ones that run, even if the two ever disagree on how to join lines.
func split(text string) ([]string, error) {
	var out []string
	var pending strings.Builder
	dataset := false
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if dataset {
			// The records of a SecDataset, up to the closing backtick.
			pending.WriteString("\n" + line)
			if strings.HasPrefix(line, "`") {
				if line != "`" {
					return nil, errors.New("the closing backtick of SecDataset must be on its own line")
				}
				out = append(out, pending.String())
				pending.Reset()
				dataset = false
			}
			continue
		}
		if line == "" {
			if pending.Len() > 0 {
				out = append(out, strings.TrimSpace(pending.String()))
				pending.Reset()
			}
			continue
		}
		if line[0] == '#' && !inQuotes(pending.String()) {
			continue
		}
		if p := pending.String(); p != "" && strings.TrimLeft(raw, " \t") != raw && !strings.HasSuffix(p, " ") && !inQuotes(p) {
			pending.WriteByte(' ')
		}
		if strings.HasSuffix(line, "`") {
			pending.WriteString(line)
			if name, _, _ := strings.Cut(pending.String(), " "); !strings.EqualFold(name, "SecDataset") {
				return nil, errors.New("only SecDataset can end a line with a backtick")
			}
			dataset = true
			continue
		}
		if rest, continued := strings.CutSuffix(line, `\`); continued {
			pending.WriteString(rest)
			continue
		}
		pending.WriteString(line)
		out = append(out, pending.String())
		pending.Reset()
	}
	if dataset {
		return nil, errors.New("SecDataset has no closing backtick")
	}
	if pending.Len() > 0 {
		out = append(out, strings.TrimSpace(pending.String()))
	}
	for _, line := range out {
		// Would make Coraza read two elements as one.
		if line == "" || line[0] == '#' || strings.HasSuffix(line, `\`) {
			return nil, fmt.Errorf("can't read directive %q", line)
		}
	}
	return out, nil
}

// inQuotes reports whether s ends inside a double-quoted argument.
func inQuotes(s string) bool {
	in := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			in = !in
		}
	}
	return in
}

// recommended is Coraza's own file. Its module doesn't export it.
//
//go:embed coraza.conf-recommended
var recommended embed.FS

// rules is the rule files inside the WAF, under the names the WAF gives them.
type rules struct{}

func (rules) Open(name string) (fs.File, error) {
	switch name = path.Clean(name); name {
	case "@recommended-conf":
		return recommended.Open("coraza.conf-recommended")
	case "@crs-setup-conf", "@crs-setup-demo-conf":
		name = "@crs-setup.conf.example"
	}
	return crs.FS.Open(name)
}

func (rules) ReadDir(name string) ([]fs.DirEntry, error) { return fs.ReadDir(crs.FS, name) }
