package handlers

import (
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
)

// signInEvent is a successful sign-in.
type signInEvent struct {
	User     *models.User
	Method   string // password, oidc or jwt
	Provider string // empty for password
	Created  bool   // the sign-in created the account
}

// auditSignIn records a successful sign-in, and before it the account that it
// created, if any. The entries belong to no project. A failure is logged and
// does not stop the sign-in.
func auditSignIn(c *gin.Context, audit AuditServiceInterface, e signInEvent) {
	record := func(action string, details models.AuditDetails) {
		err := audit.LogAction(nil, e.User, action, "user", &e.User.ID, e.User.Username, details, c.ClientIP(), c.Request.UserAgent())
		if err != nil {
			log.Printf("Failed to write the %s audit entry of user %s: %v", action, e.User.ID, err)
		}
	}
	if e.Created {
		record("create", models.AuditDetails{
			"email": e.User.Email, "role": e.User.Role, "method": e.Method, "provider": e.Provider,
		})
	}
	record("sign_in", models.AuditDetails{"method": e.Method, "provider": e.Provider})
}

// auditSettingsSave records that the current user saved a section of the
// sign-in settings. saved is what was saved, without any secret. The section is
// already saved, so a failure is only logged.
func auditSettingsSave(c *gin.Context, audit AuditServiceInterface, resourceType, name string, saved models.AuditDetails) {
	err := audit.LogAction(nil, middleware.GetCurrentUser(c), "update", resourceType, nil, name, saved, c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		log.Printf("Failed to write the update audit entry of %s: %v", resourceType, err)
	}
}
