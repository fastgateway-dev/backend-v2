package handlers

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// AuthHandler handles authentication endpoints
type AuthHandler struct {
	authService  AuthServiceInterface
	auditService AuditServiceInterface
}

// NewAuthHandler creates a new auth handler. It panics without an audit
// service.
func NewAuthHandler(authService AuthServiceInterface, auditService AuditServiceInterface) *AuthHandler {
	if auditService == nil {
		panic("handlers.NewAuthHandler: missing required dependency: AuditService")
	}
	return &AuthHandler{
		authService:  authService,
		auditService: auditService,
	}
}

// LoginRequest represents the login request body
type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

// CreateAPITokenRequest represents the create API token request body
type CreateAPITokenRequest struct {
	Name      string     `json:"name" binding:"required"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

// ChangePasswordRequest represents the change password request body
type ChangePasswordRequest struct {
	CurrentPassword string `json:"currentPassword" binding:"required"`
	NewPassword     string `json:"newPassword" binding:"required,min=8"`
}

// Login handles user login
func (h *AuthHandler) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	response, err := h.authService.Login(req.Username, req.Password)
	if errors.Is(err, services.ErrSessionCheckUnavailable) {
		respondCheckUnavailable(c, "Password sign-in check", err)
		return
	}
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}

	auditSignIn(c, h.auditService, signInEvent{User: response.User, Method: "password"})
	setRefreshCookie(c, response.RefreshToken, response.RefreshExpiresAt, requestIsHTTPS(c, ""))
	c.JSON(http.StatusOK, response)
}

// RefreshToken exchanges the refresh cookie for a new access token, and
// rotates the cookie. It takes no body: the refresh token is never visible to
// page scripts. The cookie is cleared when the session has ended, and kept when
// that could not be checked.
func (h *AuthHandler) RefreshToken(c *gin.Context) {
	refreshToken, err := c.Cookie(refreshCookieName)
	if err != nil || refreshToken == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "not signed in"})
		return
	}

	response, err := h.authService.RefreshToken(c.Request.Context(), refreshToken, c.Request.Header)
	if errors.Is(err, services.ErrSessionCheckUnavailable) {
		respondCheckUnavailable(c, "Session check", err)
		return
	}
	if err != nil {
		respondSessionEnded(c, err)
		return
	}

	setRefreshCookie(c, response.RefreshToken, response.RefreshExpiresAt, requestIsHTTPS(c, ""))
	c.JSON(http.StatusOK, response)
}

// respondCheckUnavailable answers a request whose session or sign-in could not
// be checked. The session may still be good, so the cookie stays. The cause goes
// only to the log, where check says what failed.
func respondCheckUnavailable(c *gin.Context, check string, err error) {
	log.Printf("%s failed: %v", check, err)
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": services.ErrSessionCheckUnavailable.Error()})
}

// respondSessionEnded answers a request whose session has ended, and clears its
// cookie.
func respondSessionEnded(c *gin.Context, err error) {
	clearRefreshCookie(c, requestIsHTTPS(c, ""))
	c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
}

// Logout signs the user out everywhere: it revokes every access and refresh
// token issued for them, on every device, and clears this browser's cookie.
// API tokens are not affected.
func (h *AuthHandler) Logout(c *gin.Context) {
	secure := requestIsHTTPS(c, "")
	clearRefreshCookie(c, secure)

	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}
	if err := h.authService.RevokeSessions(user.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to end sessions: " + err.Error()})
		return
	}
	c.Status(http.StatusNoContent)
}

// GetCurrentUser returns the current authenticated user
func (h *AuthHandler) GetCurrentUser(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	authMethod := middleware.GetAuthMethod(c)

	c.JSON(http.StatusOK, gin.H{
		"id":              user.ID,
		"username":        user.Username,
		"email":           user.Email,
		"role":            user.Role,
		"isActive":        user.IsActive,
		"authProvider":    user.AuthProvider,
		"providerSubject": user.ProviderSubject,
		"createdAt":       user.CreatedAt,
		"updatedAt":       user.UpdatedAt,
		"authMethod":      authMethod,
	})
}

// ListAPITokens lists API tokens for the current user
func (h *AuthHandler) ListAPITokens(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	tokens, err := h.authService.ListAPITokens(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, tokens)
}

// CreateAPIToken creates a new API token
func (h *AuthHandler) CreateAPIToken(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	var req CreateAPITokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	token, rawToken, err := h.authService.CreateAPIToken(user.ID, req.Name, req.ExpiresAt)
	if err != nil {
		if strings.Contains(err.Error(), "maximum number of API tokens") {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":        token.ID,
		"name":      token.Name,
		"token":     rawToken, // Only shown once
		"expiresAt": token.ExpiresAt,
	})
}

// RevokeAPIToken revokes an API token
func (h *AuthHandler) RevokeAPIToken(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	tokenID, err := uuid.Parse(c.Param("tokenId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid token ID"})
		return
	}

	if err := h.authService.RevokeAPIToken(tokenID, user.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.Status(http.StatusNoContent)
}

// ChangePassword handles password change for the current user. Every session of
// the user ends, except the caller's own when its refresh cookie is valid. When
// it is not, the answer is 204 without any token: with one, a session that
// started with a proxy JWT could drop its cookie to avoid the proxy check.
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	var req ChangePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Without the cookie the value is empty, which ChangePassword allows.
	refreshToken, _ := c.Cookie(refreshCookieName)
	response, err := h.authService.ChangePassword(c.Request.Context(), user.ID, req.CurrentPassword, req.NewPassword, refreshToken, c.Request.Header)
	switch {
	case errors.Is(err, services.ErrSessionCheckUnavailable):
		respondCheckUnavailable(c, "Session check", err)
		return
	case errors.Is(err, services.ErrProxySessionEnded), errors.Is(err, services.ErrAccountChanged):
		respondSessionEnded(c, err)
		return
	case errors.Is(err, services.ErrPasswordChangeFailed):
		log.Printf("Password change failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": services.ErrPasswordChangeFailed.Error()})
		return
	case err != nil:
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	case response == nil:
		c.Status(http.StatusNoContent)
		return
	}

	// Every other session of the user just ended; this one continues with
	// the new tokens.
	setRefreshCookie(c, response.RefreshToken, response.RefreshExpiresAt, requestIsHTTPS(c, ""))
	c.JSON(http.StatusOK, gin.H{
		"message":     "Password changed successfully",
		"accessToken": response.AccessToken,
		"expiresAt":   response.ExpiresAt,
	})
}

// GetAPITokenCapabilities returns API token feature status for the current user
func (h *AuthHandler) GetAPITokenCapabilities(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	if user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}

	enabled := true

	var currentCount int64
	count, err := h.authService.CountAPITokens(user.ID)
	if err == nil {
		currentCount = count
	}

	c.JSON(http.StatusOK, gin.H{
		"enabled":      enabled,
		"maxTokens":    10,
		"currentCount": currentCount,
	})
}
