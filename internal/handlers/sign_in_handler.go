package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
)

// SignInHandler handles sign-in with the JWT of an access proxy.
type SignInHandler struct {
	proxyJWT     ProxyJWTServiceInterface
	auditService AuditServiceInterface
}

// NewSignInHandler builds a SignInHandler. It panics if a dependency is
// missing.
func NewSignInHandler(proxyJWT ProxyJWTServiceInterface, auditService AuditServiceInterface) *SignInHandler {
	var missing []string
	if proxyJWT == nil {
		missing = append(missing, "ProxyJWT")
	}
	if auditService == nil {
		missing = append(missing, "AuditService")
	}
	if len(missing) > 0 {
		panic("handlers.NewSignInHandler: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &SignInHandler{proxyJWT: proxyJWT, auditService: auditService}
}

// ProxyJWT exchanges the proxy JWT on the request for a session, and answers
// like Login. It is public and takes no body. A failure leaves the refresh
// cookie alone, because the browser may hold a session of another kind.
func (h *SignInHandler) ProxyJWT(c *gin.Context) {
	result, err := h.proxyJWT.SignIn(c.Request.Context(), c.Request.Header)
	var denied *services.SignInDeniedError
	switch {
	case errors.Is(err, proxyjwt.ErrNoValidToken):
		// The error itself names the providers, which are not public.
		c.JSON(http.StatusUnauthorized, gin.H{"error": proxyjwt.ErrNoValidToken.Error()})
		return
	case errors.As(err, &denied):
		c.JSON(http.StatusForbidden, gin.H{"error": denied.Reason})
		return
	case err != nil:
		respondCheckUnavailable(c, "Proxy JWT sign-in check", err)
		return
	}

	login := result.Login
	auditSignIn(c, h.auditService, signInEvent{User: login.User, Method: "jwt", Provider: result.Provider, Created: result.Created})
	setRefreshCookie(c, login.RefreshToken, login.RefreshExpiresAt, requestIsHTTPS(c, ""))
	c.JSON(http.StatusOK, login)
}
