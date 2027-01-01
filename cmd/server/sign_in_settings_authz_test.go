package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The sign-in settings decide who gets in, so only owners may see or change
// them. The handlers in the fixture have no services: reaching one would panic
// and answer 500.
func TestSignInSettingsRoutes_OwnerOnly(t *testing.T) {
	f := newProjectRouteFixture(t)
	for _, route := range []struct{ method, path string }{
		{"GET", "/settings/sso"},
		{"PUT", "/settings/sso"},
		{"DELETE", "/settings/sso"},
		{"GET", "/settings/sign-in/policy"},
		{"PUT", "/settings/sign-in/policy"},
		{"GET", "/settings/sign-in/jwt"},
		{"PUT", "/settings/sign-in/jwt"},
		{"POST", "/settings/sign-in/jwt/test"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			for token, want := range map[string]int{f.token: http.StatusForbidden, "": http.StatusUnauthorized} {
				r := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader("{}"))
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, r)
				assert.Equal(t, want, w.Code)
			}
		})
	}
}
