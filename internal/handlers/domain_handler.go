package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// DomainSettingsResponse includes CTP settings plus BTP and extension policy
type DomainSettingsResponse struct {
	ID                   *uuid.UUID                         `json:"id,omitempty"`
	DomainID             *uuid.UUID                         `json:"domainId,omitempty"`
	ProjectID            *uuid.UUID                         `json:"projectId,omitempty"`
	Settings             *models.DomainSettingsConfig       `json:"settings,omitempty"`
	BackendTrafficPolicy *models.BackendTrafficPolicyConfig `json:"backendTrafficPolicy,omitempty"`
	ExtensionPolicy      *models.EnvoyExtensionPolicyConfig `json:"extensionPolicy,omitempty"`
	CreatedAt            *time.Time                         `json:"createdAt,omitempty"`
	UpdatedAt            *time.Time                         `json:"updatedAt,omitempty"`

	// DynamicModuleStopped reports that an admin stopped the domain's module.
	DynamicModuleStopped bool `json:"dynamicModuleStopped,omitempty"`
	// RoutesSkippingDynamicModule are the routes the domain's module doesn't
	// run on, because they have extensions of their own.
	RoutesSkippingDynamicModule []models.RouteRef `json:"routesSkippingDynamicModule,omitempty"`
}

// DomainHandler handles domain endpoints
type DomainHandler struct {
	domainService DomainServiceInterface
	auditService  AuditServiceInterface
	permChecker   *middleware.PermissionChecker
	policyReader  DomainPolicyReader
}

// NewDomainHandler creates a new domain handler
func NewDomainHandler(domainService DomainServiceInterface, auditService AuditServiceInterface, permChecker *middleware.PermissionChecker, policyReader DomainPolicyReader) *DomainHandler {
	return &DomainHandler{
		domainService: domainService,
		auditService:  auditService,
		permChecker:   permChecker,
		policyReader:  policyReader,
	}
}

// List lists domains in a project
func (h *DomainHandler) List(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	search := c.Query("search")
	status := c.Query("status")
	labels := parseLabelsFilter(c.Query("labels"))

	domains, total, err := h.domainService.ListByProjectID(projectID, page, limit, search, status, labels)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data": domains,
		"pagination": gin.H{
			"page":       page,
			"limit":      limit,
			"total":      total,
			"totalPages": (total + int64(limit) - 1) / int64(limit),
		},
	})
}

// Create creates a new domain
func (h *DomainHandler) Create(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can create domains
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can create domains"})
		return
	}

	var input services.CreateDomainInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	domain, err := h.domainService.Create(projectID, &input, user.ID)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrHostnameClaimed), errors.Is(err, services.ErrForeignRecordExists), errors.Is(err, services.ErrPortCollision):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, services.ErrDNSProviderUnavailable):
			// Return only the clean sentinel; the wrapped provider detail stays server-side.
			c.JSON(http.StatusBadGateway, gin.H{"error": services.ErrDNSProviderUnavailable.Error()})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		}
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"create",
		"domain",
		&domain.ID,
		domain.Hostname,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusCreated, domain)
}

// ListTLSSecrets returns available TLS secrets for the project
func (h *DomainHandler) ListTLSSecrets(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	namespace := c.DefaultQuery("namespace", "")

	result, err := h.domainService.ListTLSSecrets(c.Request.Context(), projectID, namespace)
	if err != nil {
		errMsg := err.Error()
		if strings.Contains(errMsg, "not managed by this project") || strings.Contains(errMsg, "namespace management not configured") {
			c.JSON(http.StatusBadRequest, gin.H{"error": errMsg})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": errMsg})
		}
		return
	}

	c.JSON(http.StatusOK, result)
}

// Get gets a domain by ID
func (h *DomainHandler) Get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	domain, err := h.domainService.GetByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Domain not found"})
		return
	}

	c.JSON(http.StatusOK, domain)
}

// Update updates a domain
func (h *DomainHandler) Update(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can update domains
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can update domains"})
		return
	}

	id, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	var input services.UpdateDomainInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	domain, err := h.domainService.Update(id, &input)
	if err != nil {
		if errors.Is(err, services.ErrGatewayApply) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"update",
		"domain",
		&domain.ID,
		domain.Hostname,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, domain)
}

// Delete deletes a domain
func (h *DomainHandler) Delete(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can delete domains
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can delete domains"})
		return
	}

	id, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	domain, err := h.domainService.GetByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Domain not found"})
		return
	}

	if err := h.domainService.Delete(id); err != nil {
		status := cleanupStatus(err, http.StatusInternalServerError)
		if errors.Is(err, services.ErrDomainHasRoutes) {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"delete",
		"domain",
		&id,
		domain.Hostname,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.Status(http.StatusNoContent)
}

// AttachCertificateRequest is the body for AttachCertificate.
type AttachCertificateRequest struct {
	CertificateID uuid.UUID `json:"certificateId" binding:"required"`
}

// AttachCertificate points a domain at a managed certificate and re-applies
// its Gateway listener.
// PUT /projects/:projectId/domains/:domainId/certificate
func (h *DomainHandler) AttachCertificate(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can manage domain certificates
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can manage domain certificates"})
		return
	}

	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	var input AttachCertificateRequest
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	domain, err := h.domainService.AttachCertificate(domainID, input.CertificateID, projectID)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrDomainNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Domain not found"})
		case errors.Is(err, services.ErrCertificateNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Certificate not found"})
		case errors.Is(err, services.ErrCertificateWrongUsage):
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		case errors.Is(err, services.ErrCertificateNotReady):
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		case errors.Is(err, services.ErrHTTP3WithMLDSA):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"attach_certificate",
		"domain",
		&domain.ID,
		domain.Hostname,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, domain)
}

// DetachCertificate clears a domain's managed certificate and re-applies its
// Gateway listener, reverting to any legacy BYO TLS secret configured on the
// domain.
// DELETE /projects/:projectId/domains/:domainId/certificate
func (h *DomainHandler) DetachCertificate(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can manage domain certificates
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can manage domain certificates"})
		return
	}

	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	domain, err := h.domainService.DetachCertificate(domainID, projectID)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrDomainNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Domain not found"})
		case errors.Is(err, services.ErrHTTP3WithMLDSA):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"detach_certificate",
		"domain",
		&domain.ID,
		domain.Hostname,
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, domain)
}

// GetDomainSettings gets the settings for a domain
func (h *DomainHandler) GetDomainSettings(c *gin.Context) {
	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	settings, err := h.domainService.GetDomainSettings(domainID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	response := &DomainSettingsResponse{}
	if settings != nil {
		response.ID = &settings.ID
		response.DomainID = &settings.DomainID
		response.ProjectID = &settings.ProjectID
		response.Settings = &settings.Config
		response.CreatedAt = &settings.CreatedAt
		response.UpdatedAt = &settings.UpdatedAt
	}

	// Fetch BTP and extension policy. The nil guard is not wiring tolerance:
	// handler tests construct the handler without a policy reader when the
	// endpoint under test does not exercise these two reads.
	if h.policyReader != nil {
		btpPolicy, err := h.policyReader.GetDomainBackendTrafficPolicy(domainID)
		if err == nil && btpPolicy != nil {
			response.BackendTrafficPolicy = &btpPolicy.Config
		}

		extPolicy, err := h.policyReader.GetDomainEnvoyExtensionPolicy(domainID)
		if err == nil && extPolicy != nil {
			response.ExtensionPolicy = &extPolicy.Config
			response.DynamicModuleStopped = extPolicy.DynamicModuleStopped
			if extPolicy.Config.DynamicModule != nil {
				response.RoutesSkippingDynamicModule, err = h.policyReader.RoutesWithOwnExtensions(domainID)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
			}
		}
	}

	c.JSON(http.StatusOK, response)
}

// UpdateDomainSettings updates the settings for a domain
func (h *DomainHandler) UpdateDomainSettings(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can update domain settings
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can manage domain settings"})
		return
	}

	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	var input services.UpdateDomainSettingsInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	settings, warnings, err := h.domainService.UpdateDomainSettings(domainID, &input)
	if err != nil {
		c.JSON(domainSettingsErrorStatus(err), gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"update",
		"domain_settings",
		&domainID,
		"",
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	// settings is nil when the write emptied every CTP/BTP/extension config
	// for this domain (see UpdateDomainSettings) -- preserve the pre-existing
	// "null" response for that case rather than wrapping it, since there are
	// never any warnings to attach to a deleted settings record.
	if settings == nil {
		c.JSON(http.StatusOK, nil)
		return
	}
	c.JSON(http.StatusOK, UpdateDomainSettingsResponse{DomainSettings: settings, Warnings: warnings})
}

// UpdateDomainSettingsResponse wraps the domain settings written by
// UpdateDomainSettings with optional operator-facing warnings, following the
// RouteResponse pattern in route_handler.go. Embedding flattens
// *models.DomainSettings in the JSON output, so this is purely additive: the
// response gains a "warnings" key and loses nothing.
//
// Named UpdateDomainSettingsResponse rather than DomainSettingsResponse
// (mtls-warning-brief.md's suggested name) because DomainSettingsResponse
// already exists above for GetDomainSettings, with an unrelated shape
// (explicit optional fields, not an embedded model).
type UpdateDomainSettingsResponse struct {
	*models.DomainSettings
	Warnings []string `json:"warnings,omitempty"`
}

// GetYAMLs returns generated K8s YAML manifests for a domain
func (h *DomainHandler) GetYAMLs(c *gin.Context) {
	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	yamls, err := h.domainService.GenerateYAMLs(domainID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, yamls)
}

// PreviewCreate returns a preview of the Gateway YAML for a proposed domain creation
func (h *DomainHandler) PreviewCreate(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	var input services.DomainCreatePreviewInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	user := middleware.GetCurrentUser(c)

	result, err := h.domainService.PreviewCreate(projectID, &input, user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, result)
}

// PreviewSettingsChanges returns a diff and AI review for proposed settings changes
func (h *DomainHandler) PreviewSettingsChanges(c *gin.Context) {
	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	var input services.DomainSettingsPreviewInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	user := middleware.GetCurrentUser(c)

	result, err := h.domainService.PreviewSettingsChanges(domainID, &input, user.ID)
	if err != nil {
		c.JSON(domainSettingsErrorStatus(err), gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, result)
}

// ListAvailableNamespaces returns namespaces eligible for domain deployment
func (h *DomainHandler) ListAvailableNamespaces(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	ctx := c.Request.Context()
	namespaces, err := h.domainService.ListAvailableNamespaces(ctx, projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"namespaces": namespaces})
}

// AddDomainMTLSCA adds a CA certificate for domain mTLS
// POST /projects/:projectId/domains/:domainId/settings/mtls/ca
func (h *DomainHandler) AddDomainMTLSCA(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can manage domain settings
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can manage domain settings"})
		return
	}

	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	var input services.AddDomainMTLSCAInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	settings, err := h.domainService.AddDomainMTLSCA(c.Request.Context(), domainID, &input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"add",
		"domain_mtls_ca",
		&domainID,
		"",
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, settings)
}

// RemoveDomainMTLSCA removes a CA certificate from domain mTLS
// DELETE /projects/:projectId/domains/:domainId/settings/mtls/ca/:caId
func (h *DomainHandler) RemoveDomainMTLSCA(c *gin.Context) {
	user := middleware.GetCurrentUser(c)
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}

	// Check permission: only Owner or Project Admin can manage domain settings
	if !h.permChecker.CanManageDomains(projectID, user) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: only project admins can manage domain settings"})
		return
	}

	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	caID := c.Param("caId")
	if caID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "CA ID is required"})
		return
	}

	settings, err := h.domainService.RemoveDomainMTLSCA(c.Request.Context(), domainID, caID)
	if err != nil {
		c.JSON(cleanupStatus(err, http.StatusBadRequest), gin.H{"error": err.Error()})
		return
	}

	// Audit log
	h.auditService.LogAction(
		&projectID,
		user,
		"remove",
		"domain_mtls_ca",
		&domainID,
		"",
		middleware.AuditDetails(c),
		c.ClientIP(),
		c.Request.UserAgent(),
	)

	c.JSON(http.StatusOK, settings)
}

// domainSettingsErrorStatus maps an error of saving or previewing domain
// settings to its HTTP status.
func domainSettingsErrorStatus(err error) int {
	switch {
	case errors.Is(err, services.ErrInvalidDomainSettings):
		return http.StatusBadRequest
	case errors.Is(err, repository.ErrTemplateBusy):
		return http.StatusConflict
	}
	return cleanupStatus(err, http.StatusInternalServerError)
}
