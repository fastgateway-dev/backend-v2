package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// CapabilityEvaluator returns the exposed version-derived capabilities for a
// project, and whether its Envoy Gateway version is known.
// *services.CapabilityService satisfies it.
type CapabilityEvaluator interface {
	Evaluate(ctx context.Context, projectID uuid.UUID) map[string]bool
	VersionKnown(ctx context.Context, projectID uuid.UUID) bool
}

// ProjectHandler handles project endpoints
type ProjectHandler struct {
	projectService ProjectServiceInterface
	auditService   AuditServiceInterface
	k8sService     services.RateLimitProbe
	capabilities   CapabilityEvaluator
}

// NewProjectHandler creates a new project handler
func NewProjectHandler(projectService ProjectServiceInterface, auditService AuditServiceInterface, k8sService services.RateLimitProbe, capabilities CapabilityEvaluator) *ProjectHandler {
	return &ProjectHandler{
		projectService: projectService,
		auditService:   auditService,
		k8sService:     k8sService,
		capabilities:   capabilities,
	}
}

// List lists projects
func (h *ProjectHandler) List(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	search := c.Query("search")
	labels := parseLabelsFilter(c.Query("labels"))

	projects, total, err := h.projectService.List(user.ID, user.Role, page, limit, search, labels)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data": projects,
		"pagination": gin.H{
			"page":       page,
			"limit":      limit,
			"total":      total,
			"totalPages": (total + int64(limit) - 1) / int64(limit),
		},
	})
}

// Create creates a new project
func (h *ProjectHandler) Create(c *gin.Context) {
	user := middleware.GetCurrentUser(c)

	var input services.CreateProjectInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	project, err := h.projectService.Create(&input, user.ID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&project.ID,
		user,
		"create",
		"project",
		&project.ID,
		project.Name,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusCreated, project)
}

// Get gets a project by ID
func (h *ProjectHandler) Get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	project, err := h.projectService.GetByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Project not found"})
		return
	}

	c.JSON(http.StatusOK, project)
}

// Update updates a project
func (h *ProjectHandler) Update(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	var input services.UpdateProjectInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	project, err := h.projectService.Update(id, &input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&project.ID,
		user,
		"update",
		"project",
		&project.ID,
		project.Name,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, project)
}

// Delete deletes a project
func (h *ProjectHandler) Delete(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	project, err := h.projectService.GetByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Project not found"})
		return
	}

	// force=true deletes the project without removing what it deployed,
	// for a cluster that is gone for good. It abandons live objects, so it
	// is for the system owner only.
	force := c.Query("force") == "true"
	if force && (user == nil || user.Role != models.UserRoleOwner) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only the owner can force-delete a project"})
		return
	}

	auditDetails := middleware.AuditDetails(c)
	deleteFn := h.projectService.Delete
	if force {
		auditDetails["force"] = true
	}
	if force {
		deleteFn = h.projectService.ForceDelete
	}
	if err := deleteFn(id); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, services.ErrProjectNotEmpty) {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	// Audit log. The project is gone, so the entry cannot carry its ID: it goes
	// to the system log.
	err = h.auditService.LogAction(
		nil,
		user,
		"delete",
		"project",
		&id,
		project.Name,
		auditDetails,
		c.ClientIP(),
		c.Request.UserAgent(),
	)
	if err != nil {
		log.Printf("Failed to write the delete audit entry of project %s: %v", id, err)
	}

	c.Status(http.StatusNoContent)
}

// TestConnection tests the Kubernetes connection
func (h *ProjectHandler) TestConnection(c *gin.Context) {
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	success, message, version, err := h.projectService.TestConnection(id)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": message,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":           success,
		"message":           message,
		"kubernetesVersion": version,
	})
}

// ListAdmins lists project admins
func (h *ProjectHandler) ListAdmins(c *gin.Context) {
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	admins, err := h.projectService.ListAdmins(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, admins)
}

// AddAdminRequest represents the request to add an admin
type AddAdminRequest struct {
	UserID uuid.UUID `json:"userId" binding:"required"`
}

// AddAdmin adds an admin to a project
func (h *ProjectHandler) AddAdmin(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	id, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	var req AddAdminRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.projectService.AddAdmin(id, req.UserID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&id,
		user,
		"add_admin",
		"project",
		&id,
		"",
		map[string]interface{}{"adminUserId": req.UserID},
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.Status(http.StatusCreated)
}

// RemoveAdmin removes an admin from a project
func (h *ProjectHandler) RemoveAdmin(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	userID, err := uuid.Parse(c.Param("userId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	if err := h.projectService.RemoveAdmin(projectID, userID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"remove_admin",
		"project",
		&projectID,
		"",
		map[string]interface{}{"adminUserId": userID},
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.Status(http.StatusNoContent)
}

// GetCapabilities returns project capabilities (e.g., rate limit availability)
func (h *ProjectHandler) GetCapabilities(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid project ID"})
		return
	}

	rateLimitAvailable, err := h.k8sService.IsRateLimitAvailable(c.Request.Context(), projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	caps := h.capabilities.Evaluate(c.Request.Context(), projectID)
	c.JSON(http.StatusOK, gin.H{
		"rateLimitAvailable":          rateLimitAvailable,
		"streamAvailable":             caps[capabilities.CapStreams],
		"healthCheckOptionsAvailable": caps[capabilities.CapHealthCheckOptions],
		"retryAfterToggleAvailable":   caps[capabilities.CapRetryAfterToggle],
		"corsOriginRegexAvailable":    caps[capabilities.CapCORSOriginRegex],
		"udpClientIPRulesAvailable":   caps[capabilities.CapUDPClientIPRules],
		"dynamicModulesAvailable":     caps[capabilities.CapDynamicModules],
		"wasmVMSharingAvailable":      caps[capabilities.CapWasmVMSharing],
		"wafRequestBodyAvailable":     caps[capabilities.CapWAFRequestBody],
		"mldsaCertificatesAvailable":  caps[capabilities.CapMLDSACertificates],
		"envoyGatewayVersionKnown":    h.capabilities.VersionKnown(c.Request.Context(), projectID),
	})
}
