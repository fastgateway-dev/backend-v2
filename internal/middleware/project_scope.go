package middleware

import (
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// scopeReader is the lookup a project scope check needs. The repository of
// each resource satisfies it.
type scopeReader[T any] interface {
	GetByID(id uuid.UUID) (*T, error)
}

// RequireTemplateScope checks that :domainTemplateId belongs to :projectId.
func RequireTemplateScope(templates scopeReader[models.DomainTemplate]) gin.HandlerFunc {
	return requireProjectScope("domainTemplateId", "domain template", templates, func(t *models.DomainTemplate) uuid.UUID { return t.ProjectID })
}

// RequireNamespaceScope checks that :namespaceId belongs to :projectId.
func RequireNamespaceScope(namespaces scopeReader[models.ProjectNamespace]) gin.HandlerFunc {
	return requireProjectScope("namespaceId", "namespace", namespaces, func(n *models.ProjectNamespace) uuid.UUID { return n.ProjectID })
}

// RequirePresetScope checks that :presetId belongs to :projectId.
func RequirePresetScope(presets scopeReader[models.PermissionPreset]) gin.HandlerFunc {
	return requireProjectScope("presetId", "preset", presets, func(p *models.PermissionPreset) uuid.UUID { return p.ProjectID })
}

// RequireApprovalScope checks that :approvalId belongs to :projectId. Client
// attachment approvals are in the same table, so it covers both groups.
func RequireApprovalScope(approvals scopeReader[models.Approval]) gin.HandlerFunc {
	return requireProjectScope("approvalId", "approval", approvals, func(a *models.Approval) uuid.UUID { return a.ProjectID })
}

// requireProjectScope reports a resource of another project exactly like a
// missing one (404), so IDs of other projects cannot be probed. Paths without
// the parameter (lists, creates, previews) pass through. It runs after the
// permission check of the group, so the caller already has access to
// :projectId; handlers below it can trust that the resource is that project's.
func requireProjectScope[T any](param, resource string, reader scopeReader[T], projectOf func(*T) uuid.UUID) gin.HandlerFunc {
	notFound := upperFirst(resource) + " not found"
	return func(c *gin.Context) {
		raw := c.Param(param)
		if raw == "" {
			c.Next()
			return
		}
		projectID, err := uuid.Parse(c.Param("projectId"))
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid project ID")
			return
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid "+resource+" ID")
			return
		}
		found, err := reader.GetByID(id)
		if !scopeFound(c, err, notFound) {
			return
		}
		if projectOf(found) != projectID {
			scopeAbort(c, http.StatusNotFound, notFound)
			return
		}
		c.Next()
	}
}

func upperFirst(s string) string {
	return string(s[0]-'a'+'A') + s[1:]
}
