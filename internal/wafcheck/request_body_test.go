package wafcheck

import (
	"net/url"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// With body checks on, the WAF finds an attack in the body as it does in the
// query string. It reads only the first 16 KB, so a longer body arrives cut
// off, and a cut JSON or XML document must still be understood.
func TestGeneratedDirectives_InspectRequestBody(t *testing.T) {
	on := true
	waf := newWAF(t, models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}, InspectRequestBody: &on})
	without := newWAF(t, models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}})

	const attack = "' union select password from users--"
	multipart := func(value, file string) string {
		return "--XX\r\nContent-Disposition: form-data; name=\"q\"\r\n\r\n" + value +
			"\r\n--XX\r\nContent-Disposition: form-data; name=\"f\"; filename=\"a.txt\"\r\nContent-Type: text/plain\r\n\r\n" + file + "\r\n--XX--\r\n"
	}
	for format, tc := range map[string]struct {
		contentType string
		body        func(value, padding string) string
	}{
		"form":      {"application/x-www-form-urlencoded", func(v, p string) string { return "q=" + url.QueryEscape(v) + "&p=" + url.QueryEscape(p) }},
		"JSON":      {"application/json; charset=utf-8", func(v, p string) string { return `{"q":"` + v + `","p":"` + p + `"}` }},
		"JSON API":  {"application/vnd.api+json", func(v, p string) string { return `{"q":"` + v + `","p":"` + p + `"}` }},
		"XML":       {"text/xml", func(v, p string) string { return "<a><q>" + v + "</q><p>" + p + "</p></a>" }},
		"multipart": {"multipart/form-data; boundary=XX", multipart},
	} {
		for size, padding := range map[string]string{"small": "x", "100 KB": strings.Repeat("hello world ", 8500)} {
			t.Run(format+" "+size, func(t *testing.T) {
				bad := request{contentType: tc.contentType, body: tc.body(attack, padding)}
				if !blocks(t, waf, bad) {
					t.Error("the attack passed")
				}
				if blocks(t, without, bad) {
					t.Error("blocked with body checks off, so this does not test them")
				}
				if blocks(t, waf, request{contentType: tc.contentType, body: tc.body("hello", padding)}) {
					t.Error("a normal request was blocked")
				}
			})
		}
	}
}
