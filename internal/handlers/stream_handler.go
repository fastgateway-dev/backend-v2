package handlers

import (
	"errors"
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// CreateStreamRequest is the JSON body for POST /projects/:projectId/streams.
type CreateStreamRequest struct {
	Name              string    `json:"name" binding:"required"`
	Namespace         string    `json:"namespace" binding:"required"`
	GatewayTemplateID uuid.UUID `json:"gatewayTemplateId" binding:"required"`
	// Ports are the (transport, port) pairs the stream claims; its Gateway
	// listens on exactly these. At least one is required.
	Ports []models.StreamPort `json:"ports" binding:"required,min=1"`
}

// UpdateStreamRequest is the JSON body for PATCH /projects/:projectId/streams/:streamId.
// The Gateway Template is immutable, so only the name and the claimed ports can
// change. An omitted field is left as is; ports, when sent, replace the claim set.
type UpdateStreamRequest struct {
	Name  *string              `json:"name"`
	Ports *[]models.StreamPort `json:"ports"`
}

// StreamHandler handles L4 stream endpoints.
type StreamHandler struct {
	streamService StreamServiceInterface
	views         StreamViewServiceInterface
	auditService  AuditServiceInterface
	permChecker   *middleware.PermissionChecker
}

// NewStreamHandler creates a new stream handler.
func NewStreamHandler(streamService StreamServiceInterface, views StreamViewServiceInterface, auditService AuditServiceInterface, permChecker *middleware.PermissionChecker) *StreamHandler {
	return &StreamHandler{streamService: streamService, views: views, auditService: auditService, permChecker: permChecker}
}

// streamError maps service errors to HTTP responses. Unknown errors are 500.
func streamError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrTemplateNotStreamEnabled), errors.Is(err, services.ErrInvalidStreamName), errors.Is(err, services.ErrStreamNamespaceNotRegistered), errors.Is(err, services.ErrStreamNamespaceNotDeployable), errors.Is(err, services.ErrStreamTemplateImmutable), errors.Is(err, services.ErrStreamsUnsupported), errors.Is(err, services.ErrPortOutOfRange),
		errors.Is(err, services.ErrNoStreamPorts), errors.Is(err, services.ErrInvalidStreamPort), errors.Is(err, services.ErrReservedPort), errors.Is(err, services.ErrInvalidListenerPort):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrStreamHasRoutes), errors.Is(err, services.ErrStreamNameTaken), errors.Is(err, services.ErrStreamPortInUse), errors.Is(err, services.ErrPortCollision):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrStreamNotFound), errors.Is(err, services.ErrStreamTemplateNotFound), errors.Is(err, services.ErrStreamTemplateWrongProject):
		// Cross-project template references are reported as not-found.
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrClusterCleanup):
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}

// loadStream resolves :streamId and verifies it belongs to :projectId, writing
// the error response itself. A stream in another project is reported as not
// found so IDs cannot be probed across projects.
func (h *StreamHandler) loadStream(c *gin.Context, projectID uuid.UUID) (*models.Stream, bool) {
	id, err := uuid.Parse(c.Param("streamId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid stream ID"})
		return nil, false
	}
	stream, err := h.streamService.Get(id)
	if err != nil {
		streamError(c, err)
		return nil, false
	}
	if stream.ProjectID != projectID {
		c.JSON(http.StatusNotFound, gin.H{"error": services.ErrStreamNotFound.Error()})
		return nil, false
	}
	return stream, true
}

// List lists streams in a project, each with its entry point mode, template
// name, route count and ports.
func (h *StreamHandler) List(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	streams, err := h.views.ListWithSummary(projectID)
	if err != nil {
		streamError(c, err)
		return
	}
	if streams == nil {
		streams = []services.StreamListItem{}
	}
	c.JSON(http.StatusOK, gin.H{"data": streams})
}

// Create creates a stream.
func (h *StreamHandler) Create(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can create streams"})
		return
	}

	var req CreateStreamRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := services.ValidateStreamName(req.Name); err != nil {
		streamError(c, err)
		return
	}

	stream, err := h.streamService.Create(projectID, services.CreateStreamInput{
		Name:              req.Name,
		Namespace:         req.Namespace,
		GatewayTemplateID: req.GatewayTemplateID,
		Ports:             models.StreamPorts(req.Ports),
	}, user)
	if err != nil {
		streamError(c, err)
		return
	}

	h.auditService.LogAction(&projectID, user, "create", "stream", &stream.ID, stream.Name,
		middleware.AuditDetails(c), c.ClientIP(), c.Request.UserAgent())

	c.JSON(http.StatusCreated, stream)
}

// Get gets a stream by ID.
func (h *StreamHandler) Get(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	stream, ok := h.loadStream(c, projectID)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, stream)
}

// Update renames a stream and/or replaces its claimed ports (409 when a port
// still in use by a route would be dropped).
func (h *StreamHandler) Update(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can update streams"})
		return
	}
	existing, ok := h.loadStream(c, projectID)
	if !ok {
		return
	}

	var req UpdateStreamRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if req.Name != nil {
		if err := services.ValidateStreamName(*req.Name); err != nil {
			streamError(c, err)
			return
		}
	}

	in := services.UpdateStreamInput{Name: req.Name}
	if req.Ports != nil {
		ports := models.StreamPorts(*req.Ports)
		in.Ports = &ports
	}
	stream, err := h.streamService.Update(existing.ID, in)
	if err != nil {
		streamError(c, err)
		return
	}

	h.auditService.LogAction(&projectID, user, "update", "stream", &stream.ID, stream.Name,
		middleware.AuditDetails(c), c.ClientIP(), c.Request.UserAgent())

	c.JSON(http.StatusOK, stream)
}

// Delete deletes a stream; 409 while it still has routes.
func (h *StreamHandler) Delete(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can delete streams"})
		return
	}
	stream, ok := h.loadStream(c, projectID)
	if !ok {
		return
	}

	if err := h.streamService.Delete(stream.ID); err != nil {
		streamError(c, err)
		return
	}

	h.auditService.LogAction(&projectID, user, "delete", "stream", &stream.ID, stream.Name,
		middleware.AuditDetails(c), c.ClientIP(), c.Request.UserAgent())

	c.Status(http.StatusNoContent)
}

// GetEntrypoint returns the stream's entry point: dedicated or shared IP, the
// address, who shares it, and the port map (taken and reserved ports).
func (h *StreamHandler) GetEntrypoint(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	stream, ok := h.loadStream(c, projectID)
	if !ok {
		return
	}
	ep, err := h.views.StreamEntrypoint(c.Request.Context(), stream)
	if err != nil {
		streamError(c, err)
		return
	}
	c.JSON(http.StatusOK, ep)
}

// GetTemplateEntrypoint returns the entry point a new stream on the gateway
// template would join (the stream create form shows it before a stream
// exists). A template of another project is reported as not found.
func (h *StreamHandler) GetTemplateEntrypoint(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	templateID, err := uuid.Parse(c.Param("domainTemplateId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain template ID"})
		return
	}
	ep, err := h.views.TemplateEntrypoint(c.Request.Context(), projectID, templateID)
	if err != nil {
		streamError(c, err)
		return
	}
	c.JSON(http.StatusOK, ep)
}
