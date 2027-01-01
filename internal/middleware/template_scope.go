package middleware

import (
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// TemplateScopeReader is the lookup RequireTemplateScope needs.
// *repository.DomainTemplateRepository satisfies it.
type TemplateScopeReader interface {
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
}

// RequireTemplateScope checks that :domainTemplateId belongs to :projectId.
// Like RequireDomainScope, it reports a template of another project exactly
// like a missing one (404), and lets paths without the ID through. It runs
// after the permission check of the group, so the caller already has access to
// :projectId; handlers below it can trust that the template is that project's.
func RequireTemplateScope(templates TemplateScopeReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		templateParam := c.Param("domainTemplateId")
		if templateParam == "" {
			c.Next()
			return
		}
		projectID, err := uuid.Parse(c.Param("projectId"))
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid project ID")
			return
		}
		templateID, err := uuid.Parse(templateParam)
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid domain template ID")
			return
		}
		template, err := templates.GetByID(templateID)
		if !scopeFound(c, err, "Domain template not found") {
			return
		}
		if template.ProjectID != projectID {
			scopeAbort(c, http.StatusNotFound, "Domain template not found")
			return
		}
		c.Next()
	}
}
