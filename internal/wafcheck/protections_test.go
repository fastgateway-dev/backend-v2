package wafcheck

import (
	"net/url"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// Turning a protection off lets its attack pass and no other one.
func TestGeneratedDirectives_DisabledProtections(t *testing.T) {
	attacks := map[string]request{
		"sql-injection":      {query: "q=" + url.QueryEscape("' union select password from users--")},
		"xss":                {query: "q=" + url.QueryEscape("<script>alert(1)</script>")},
		"command-injection":  {query: "q=" + url.QueryEscape("$(whoami)")},
		"file-access":        {query: "q=" + url.QueryEscape("../../../../home/x")},
		"scanners":           {query: "q=hi", headers: map[string]string{"User-Agent": "sqlmap/1.0"}},
		"malformed-requests": {query: "q=" + url.QueryEscape("a\r\nSet-Cookie: x=1")},
		"session-fixation":   {query: "PHPSESSID=abc123", headers: map[string]string{"Referer": "https://evil.example/"}},
		"php":                {query: "q=" + url.QueryEscape("<?php phpinfo();")},
		"java":               {query: "q=" + url.QueryEscape("java.lang.Runtime")},
		"other-languages":    {query: "q=" + url.QueryEscape("_$$ND_FUNC$$_")},
	}
	if len(attacks) != len(models.WafProtections) {
		t.Fatalf("%d attacks for %d protections", len(attacks), len(models.WafProtections))
	}

	all := newWAF(t, models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}})
	for name, attack := range attacks {
		if !blocks(t, all, attack) {
			t.Errorf("%s: passes with every protection on", name)
		}
	}
	for _, off := range models.WafProtections {
		t.Run(off.Name, func(t *testing.T) {
			waf := newWAF(t, models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}, DisabledProtections: []string{off.Name}})
			for name, attack := range attacks {
				if got, want := blocks(t, waf, attack), name != off.Name; got != want {
					t.Errorf("%s: blocked = %v, want %v", name, got, want)
				}
			}
		})
	}
}
