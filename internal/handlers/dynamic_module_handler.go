package handlers

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// DynamicModuleHandler lists the dynamic modules of a gateway template, and
// stops them or allows them again.
type DynamicModuleHandler struct {
	modules      TemplateModuleManager
	templates    TemplateReader
	auditService AuditServiceInterface
}

// NewDynamicModuleHandler creates a DynamicModuleHandler.
func NewDynamicModuleHandler(modules TemplateModuleManager, templates TemplateReader, auditService AuditServiceInterface) *DynamicModuleHandler {
	return &DynamicModuleHandler{modules: modules, templates: templates, auditService: auditService}
}

var moduleChecksum = regexp.MustCompile(`^[a-f0-9]{64}$`)

// List returns the template's modules and who uses them.
func (h *DynamicModuleHandler) List(c *gin.Context) {
	id, err := uuid.Parse(c.Param("domainTemplateId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain template ID"})
		return
	}
	modules, err := h.modules.List(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": modules})
}

// Stop takes a module out of every gateway of the template at once.
func (h *DynamicModuleHandler) Stop(c *gin.Context) { h.change(c, "stop") }

// Allow undoes Stop.
func (h *DynamicModuleHandler) Allow(c *gin.Context) { h.change(c, "allow") }

func (h *DynamicModuleHandler) change(c *gin.Context, action string) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	id, err := uuid.Parse(c.Param("domainTemplateId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain template ID"})
		return
	}
	sha256 := c.Param("sha256")
	if !moduleChecksum.MatchString(sha256) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "The checksum must be 64 lowercase hexadecimal characters"})
		return
	}
	template, err := h.templates.GetByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Domain template not found"})
		return
	}

	// A closed tab or a proxy timeout must not leave it half done.
	ctx := context.WithoutCancel(c.Request.Context())
	var urls []string
	if action == "stop" {
		urls, err = h.modules.Stop(ctx, id, sha256, user.ID)
	} else {
		urls, err = h.modules.Allow(ctx, id, sha256)
	}

	var failed *services.PoliciesFailedError
	partly := errors.As(err, &failed) || errors.Is(err, services.ErrGatewayNotUpdated)
	if err == nil || partly {
		details := middleware.AuditDetails(c)
		details["urls"], details["sha256"], details["domainTemplate"] = urls, sha256, template.Name
		if partly {
			details["incomplete"] = true
		}
		h.auditService.LogAction(&projectID, user, action, "dynamicmodule", &id, sha256, details, c.ClientIP(), c.Request.UserAgent())
	}

	switch {
	case err == nil:
		c.Status(http.StatusNoContent)
	case failed != nil:
		policies := failed.Policies
		if policies == nil {
			policies = []string{}
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error(), "policies": policies})
	case partly:
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrModuleNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case errors.Is(err, repository.ErrTemplateBusy), errors.Is(err, services.ErrTooManyModules):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}
