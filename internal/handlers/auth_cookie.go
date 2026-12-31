package handlers

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// The refresh token lives only in this cookie. HttpOnly keeps it out of
// reach of page scripts, so an XSS can't copy it out; SameSite=Strict keeps
// other sites from sending it; the path limits it to the auth endpoints that
// need it (refresh, logout, change password), so it does not ride along on
// every API call.
const (
	refreshCookieName = "fg_refresh"
	refreshCookiePath = "/api/v1/auth"
)

// requestIsHTTPS reports whether the browser reached FastGateway over https,
// which decides the cookie's Secure flag. The backend usually sits behind the
// frontend's proxy and an ingress, so its own connection is plain http; the
// browser's scheme shows in X-Forwarded-Proto, in the Origin header of a
// fetch, or in the configured base URL.
func requestIsHTTPS(c *gin.Context, baseURL string) bool {
	if c.Request.TLS != nil {
		return true
	}
	if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
		first := strings.TrimSpace(strings.Split(proto, ",")[0])
		if strings.EqualFold(first, "https") {
			return true
		}
	}
	if strings.HasPrefix(strings.ToLower(c.GetHeader("Origin")), "https://") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(baseURL), "https://")
}

func setRefreshCookie(c *gin.Context, token string, expires time.Time, secure bool) {
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     refreshCookieName,
		Value:    token,
		Path:     refreshCookiePath,
		MaxAge:   maxAge,
		Expires:  expires,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	})
}

func clearRefreshCookie(c *gin.Context, secure bool) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     refreshCookiePath,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	})
}
