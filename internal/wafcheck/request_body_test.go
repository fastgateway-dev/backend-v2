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

// The cut at 16 KB can land inside a character or its %XX code. That is our
// doing, so the encoding rules must not count it against a normal form.
func TestGeneratedDirectives_CutFormWithOtherAlphabets(t *testing.T) {
	on := true
	for _, paranoia := range []int{1, 2} {
		threshold := 3 // one encoding rule is enough to block
		waf := newWAF(t, models.WafPolicyConfig{Mode: "block", Rulesets: []string{"owasp-crs"}, ParanoiaLevel: &paranoia, AnomalyThreshold: &threshold, InspectRequestBody: &on})
		for _, text := range []string{"你好世界", "café "} {
			long := url.QueryEscape(strings.Repeat(text, 3000))
			for shift := range 12 {
				prefix := "q=" + strings.Repeat("a", shift)
				if blocks(t, waf, request{contentType: "application/x-www-form-urlencoded", body: prefix + long}) {
					t.Errorf("paranoia %d: %q blocked at offset %d", paranoia, text, shift)
				}
			}
			if !blocks(t, waf, request{contentType: "application/x-www-form-urlencoded", body: "a=" + url.QueryEscape("' union select password from users--") + "&q=" + long}) {
				t.Errorf("paranoia %d: attack before %q passed", paranoia, text)
			}
		}
		// A short body is not cut, so broken encoding in it still counts.
		if !blocks(t, waf, request{contentType: "application/x-www-form-urlencoded", body: "q=%E4%BD"}) {
			t.Errorf("paranoia %d: broken UTF-8 in a short form passed", paranoia)
		}
	}
}
