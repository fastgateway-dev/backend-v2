package middleware

import (
	"errors"
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// DomainScopeReader, RouteScopeReader and AttachmentScopeReader are the
// lookups RequireDomainScope needs. *repository.DomainRepository,
// *repository.RouteRepository and *repository.ClientAttachmentRepository
// satisfy them.
type DomainScopeReader interface {
	GetByID(id uuid.UUID) (*models.Domain, error)
}

type RouteScopeReader interface {
	GetByID(id uuid.UUID) (*models.Route, error)
}

type AttachmentScopeReader interface {
	GetByID(id uuid.UUID) (*models.ClientRouteAttachment, error)
}

// RequireDomainScope checks that every ID in a domain-scoped path belongs to
// the one before it: :domainId to :projectId, :routeId to :domainId, and
// :attachmentId to :routeId. A mismatch is reported exactly like a missing
// resource (404), so IDs of other projects cannot be probed. Paths without
// :domainId (the domain list, tls-secrets, preview-create...) pass through.
//
// It runs after RequireProjectAccess on the project's domains group, so the
// caller is already known to be a member of :projectId; handlers below it can
// trust that the domain, route and attachment are that project's.
func RequireDomainScope(domains DomainScopeReader, routes RouteScopeReader, attachments AttachmentScopeReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		domainParam := c.Param("domainId")
		if domainParam == "" {
			c.Next()
			return
		}
		projectID, err := uuid.Parse(c.Param("projectId"))
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid project ID")
			return
		}
		domainID, err := uuid.Parse(domainParam)
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid domain ID")
			return
		}
		domain, err := domains.GetByID(domainID)
		if !scopeFound(c, err, "Domain not found") {
			return
		}
		if domain.ProjectID != projectID {
			scopeAbort(c, http.StatusNotFound, "Domain not found")
			return
		}

		routeParam := c.Param("routeId")
		if routeParam == "" {
			c.Next()
			return
		}
		routeID, err := uuid.Parse(routeParam)
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid route ID")
			return
		}
		route, err := routes.GetByID(routeID)
		if !scopeFound(c, err, "Route not found") {
			return
		}
		if route.DomainID == nil || *route.DomainID != domainID {
			scopeAbort(c, http.StatusNotFound, "Route not found")
			return
		}

		attachmentParam := c.Param("attachmentId")
		if attachmentParam == "" {
			c.Next()
			return
		}
		attachmentID, err := uuid.Parse(attachmentParam)
		if err != nil {
			scopeAbort(c, http.StatusBadRequest, "Invalid attachment ID")
			return
		}
		attachment, err := attachments.GetByID(attachmentID)
		if !scopeFound(c, err, "Attachment not found") {
			return
		}
		if attachment.RouteID != routeID {
			scopeAbort(c, http.StatusNotFound, "Attachment not found")
			return
		}
		c.Next()
	}
}

// scopeFound aborts the request when a scope lookup failed: 404 for a missing
// row, 500 for anything else. It reports whether the request may continue.
func scopeFound(c *gin.Context, err error, notFound string) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		scopeAbort(c, http.StatusNotFound, notFound)
		return false
	}
	scopeAbort(c, http.StatusInternalServerError, "Failed to check resource scope")
	return false
}

func scopeAbort(c *gin.Context, status int, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": msg})
}
