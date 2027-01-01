package handlers

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
)

// SignInHandler handles sign-in with the JWT of an access proxy, and the
// settings for it and for the sign-in policy.
type SignInHandler struct {
	proxyJWT     ProxyJWTServiceInterface
	settings     SignInSettingsServiceInterface
	auditService AuditServiceInterface
}

// NewSignInHandler builds a SignInHandler. It panics if a dependency is
// missing.
func NewSignInHandler(proxyJWT ProxyJWTServiceInterface, settings SignInSettingsServiceInterface, auditService AuditServiceInterface) *SignInHandler {
	var missing []string
	if proxyJWT == nil {
		missing = append(missing, "ProxyJWT")
	}
	if settings == nil {
		missing = append(missing, "Settings")
	}
	if auditService == nil {
		missing = append(missing, "AuditService")
	}
	if len(missing) > 0 {
		panic("handlers.NewSignInHandler: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &SignInHandler{proxyJWT: proxyJWT, settings: settings, auditService: auditService}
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

// GetPolicy returns the sign-in policy (owner only).
func (h *SignInHandler) GetPolicy(c *gin.Context) {
	policy, err := h.settings.GetPolicy()
	if err != nil {
		respondSettingsError(c, "read", err)
		return
	}
	c.JSON(http.StatusOK, policy)
}

// UpdatePolicy saves the sign-in policy (owner only).
func (h *SignInHandler) UpdatePolicy(c *gin.Context) {
	var input services.SignInPolicyInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	policy, err := h.settings.UpdatePolicy(input)
	if err != nil {
		respondSettingsError(c, "save", err)
		return
	}
	auditSettingsSave(c, h.auditService, "sign_in_policy", "Sign-in policy", models.AuditDetails{
		"allowedDomains": policy.AllowedDomains,
		"allowedEmails":  policy.AllowedEmails,
		"autoRegister":   policy.AutoRegister,
		"forceSSO":       policy.ForceSSO,
	})
	c.JSON(http.StatusOK, policy)
}

// GetJWT returns the settings of JWT sign-in (owner only).
func (h *SignInHandler) GetJWT(c *gin.Context) {
	settings, err := h.settings.GetJWT()
	if err != nil {
		respondSettingsError(c, "read", err)
		return
	}
	c.JSON(http.StatusOK, settings)
}

// UpdateJWT saves the settings of JWT sign-in (owner only).
func (h *SignInHandler) UpdateJWT(c *gin.Context) {
	var input services.JWTSettingsInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	settings, err := h.settings.UpdateJWT(input)
	if err != nil {
		respondSettingsError(c, "save", err)
		return
	}
	auditSettingsSave(c, h.auditService, "sign_in_jwt", "JWT sign-in", models.AuditDetails{
		"enabled":   settings.Enabled,
		"providers": settings.Providers,
	})
	c.JSON(http.StatusOK, settings)
}

// TestJWT checks one provider, saved or not, against the JWT on this request
// (owner only). A failed check is a result, not an error. Nothing is saved, so
// nothing is audited.
func (h *SignInHandler) TestJWT(c *gin.Context) {
	var provider services.JWTProviderInput
	if err := c.ShouldBindJSON(&provider); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	result, err := h.settings.TestJWT(c.Request.Context(), c.Request.Header, provider)
	if err != nil {
		respondSettingsError(c, "test", err)
		return
	}
	c.JSON(http.StatusOK, result)
}

// respondSettingsError answers a request for the sign-in settings that failed:
// 400 for a value the owner can correct, and 500 for the rest, whose cause goes
// only to the log. action is read, save or test.
func respondSettingsError(c *gin.Context, action string, err error) {
	var invalid *services.InvalidSettingError
	if errors.As(err, &invalid) {
		c.JSON(http.StatusBadRequest, gin.H{"error": invalid.Reason})
		return
	}
	log.Printf("Failed to %s the sign-in settings: %v", action, err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "can't " + action + " the sign-in settings right now, try again"})
}
