package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// SSOHandler handles SSO/OIDC endpoints
type SSOHandler struct {
	ssoService      SSOServiceInterface
	settingsService SystemSettingsServiceInterface
	auditService    AuditServiceInterface
	frontendURL     string // fallback if settings service unavailable
}

// NewSSOHandler creates a new SSO handler. It panics without an audit service.
func NewSSOHandler(ssoService SSOServiceInterface, settingsService SystemSettingsServiceInterface, auditService AuditServiceInterface, frontendURL string) *SSOHandler {
	if auditService == nil {
		panic("handlers.NewSSOHandler: missing required dependency: AuditService")
	}
	return &SSOHandler{
		ssoService:      ssoService,
		settingsService: settingsService,
		auditService:    auditService,
		frontendURL:     frontendURL,
	}
}

// GetPublicConfig returns SSO status for the login page (public, no auth required)
func (h *SSOHandler) GetPublicConfig(c *gin.Context) {
	config, err := h.ssoService.GetPublicConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, config)
}

// GetConfig returns the OIDC settings (owner only)
func (h *SSOHandler) GetConfig(c *gin.Context) {
	config, err := h.ssoService.GetConfig()
	if err != nil {
		respondSettingsError(c, "read", err)
		return
	}
	c.JSON(http.StatusOK, config)
}

// UpdateConfig saves the OIDC settings (owner only). A body with a field of the
// sign-in policy is refused: ignoring it would let the caller believe that, for
// example, an allowlist was saved.
func (h *SSOHandler) UpdateConfig(c *gin.Context) {
	var sent map[string]json.RawMessage
	if err := c.ShouldBindBodyWith(&sent, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if field := policyFieldIn(sent); field != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": field + " has moved to PUT /settings/sign-in/policy"})
		return
	}
	var input services.SSOConfigInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	config, err := h.ssoService.UpdateConfig(input)
	if err != nil {
		respondSettingsError(c, "save", err)
		return
	}
	auditSettingsSave(c, h.auditService, "sso", "SSO", models.AuditDetails{
		"enabled":             config.Enabled,
		"providerName":        config.ProviderName,
		"issuerUrl":           config.IssuerURL,
		"clientId":            config.ClientID,
		"scopes":              config.Scopes,
		"clientSecretChanged": input.ChangesClientSecret(),
	})
	c.JSON(http.StatusOK, config)
}

// policyFieldIn returns the first field of the sign-in policy among the keys,
// or "". It ignores case, as encoding/json does for the keys it reads.
func policyFieldIn(body map[string]json.RawMessage) string {
	for _, field := range []string{"allowedDomains", "allowedEmails", "autoRegister", "forceSSO"} {
		for key := range body {
			if strings.EqualFold(key, field) {
				return field
			}
		}
	}
	return ""
}

// DisableSSO turns OIDC off (owner only)
func (h *SSOHandler) DisableSSO(c *gin.Context) {
	if err := h.ssoService.DisableSSO(); err != nil {
		respondSettingsError(c, "save", err)
		return
	}
	auditSettingsSave(c, h.auditService, "sso", "SSO", models.AuditDetails{"enabled": false})
	c.JSON(http.StatusOK, gin.H{"message": "SSO disabled"})
}

// Authorize redirects to the IdP's authorization endpoint (public)
func (h *SSOHandler) Authorize(c *gin.Context) {
	callbackURL := fmt.Sprintf("%s/api/v1/auth/sso/callback", h.getBaseURL(c))

	authURL, err := h.ssoService.GetAuthorizeURL(callbackURL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.Redirect(http.StatusFound, authURL)
}

// Callback handles the IdP callback (public)
func (h *SSOHandler) Callback(c *gin.Context) {
	code := c.Query("code")
	state := c.Query("state")
	errParam := c.Query("error")

	if errParam != "" {
		errDesc := c.Query("error_description")
		redirectURL := fmt.Sprintf("%s/login?error=%s", h.getFrontendURL(), url.QueryEscape(errDesc))
		c.Redirect(http.StatusFound, redirectURL)
		return
	}

	if code == "" {
		redirectURL := fmt.Sprintf("%s/login?error=%s", h.getFrontendURL(), url.QueryEscape("missing authorization code"))
		c.Redirect(http.StatusFound, redirectURL)
		return
	}

	callbackURL := fmt.Sprintf("%s/api/v1/auth/sso/callback", h.getBaseURL(c))

	result, err := h.ssoService.HandleCallback(c.Request.Context(), code, state, callbackURL)
	if err != nil {
		redirectURL := fmt.Sprintf("%s/login?error=%s", h.getFrontendURL(), url.QueryEscape(err.Error()))
		c.Redirect(http.StatusFound, redirectURL)
		return
	}

	auditSignIn(c, h.auditService, signInEvent{User: result.User, Method: "oidc", Provider: result.ProviderName, Created: result.IsNewUser})

	// Tokens never go in the URL, where they would land in browser history,
	// proxy logs and Referer headers. The refresh token goes in its HttpOnly
	// cookie; the callback page exchanges it for an access token.
	expires := time.Now().Add(h.settingsService.GetRefreshTokenExpiry())
	setRefreshCookie(c, result.RefreshToken, expires, requestIsHTTPS(c, h.getFrontendURL()))
	c.Redirect(http.StatusFound, h.getFrontendURL()+"/login/callback")
}

// getFrontendURL returns the frontend URL for redirects
func (h *SSOHandler) getFrontendURL() string {
	if h.settingsService != nil {
		if baseURL := h.settingsService.GetBaseURL(); baseURL != "" {
			return baseURL
		}
	}
	return h.frontendURL
}

// getBaseURL returns the configured base URL, falling back to request-derived URL
func (h *SSOHandler) getBaseURL(c *gin.Context) string {
	if h.settingsService != nil {
		if baseURL := h.settingsService.GetBaseURL(); baseURL != "" {
			return baseURL
		}
	}
	// Fallback: derive from request
	scheme := "http"
	if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s", scheme, c.Request.Host)
}
