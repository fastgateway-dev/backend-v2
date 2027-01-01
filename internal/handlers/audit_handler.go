package handlers

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// AuditHandler handles audit log endpoints
type AuditHandler struct {
	auditService AuditServiceInterface
}

// NewAuditHandler creates a new audit handler
func NewAuditHandler(auditService AuditServiceInterface) *AuditHandler {
	return &AuditHandler{
		auditService: auditService,
	}
}

// List lists audit logs for a project
func (h *AuditHandler) List(c *gin.Context) {
	projectID, ok := auditProjectID(c)
	if !ok {
		return
	}

	writeAuditList(c, func(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error) {
		return h.auditService.ListByProjectID(projectID, page, limit, resourceType, action, userID)
	})
}

// ListSystem lists the audit logs that have no project
func (h *AuditHandler) ListSystem(c *gin.Context) {
	writeAuditList(c, h.auditService.ListSystem)
}

// Export exports audit logs as CSV
func (h *AuditHandler) Export(c *gin.Context) {
	projectID, ok := auditProjectID(c)
	if !ok {
		return
	}

	writeAuditCSV(c, func(resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error) {
		return h.auditService.ExportByProjectID(projectID, resourceType, action, userID)
	})
}

// ExportSystem exports the audit logs that have no project as CSV
func (h *AuditHandler) ExportSystem(c *gin.Context) {
	writeAuditCSV(c, h.auditService.ExportSystem)
}

// Cleanup deletes audit logs older than the specified number of days
func (h *AuditHandler) Cleanup(c *gin.Context) {
	projectID, ok := auditProjectID(c)
	if !ok {
		return
	}

	cleanUpAudit(c, func(days int) (int64, error) {
		return h.auditService.CleanupOlderThan(projectID, days)
	})
}

// CleanupSystem deletes audit logs without a project that are older than the
// specified number of days
func (h *AuditHandler) CleanupSystem(c *gin.Context) {
	cleanUpAudit(c, h.auditService.CleanupSystemOlderThan)
}

// The helpers below are shared by the project and the system audit log, so that
// both take the same parameters and give the same answers.

func auditProjectID(c *gin.Context) (uuid.UUID, bool) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return uuid.Nil, false
	}
	return projectID, true
}

// auditFilters reads the filters. A userId that is not a UUID is ignored.
func auditFilters(c *gin.Context) (resourceType, action string, userID *uuid.UUID) {
	if id, err := uuid.Parse(c.Query("userId")); err == nil {
		userID = &id
	}
	return c.Query("resourceType"), c.Query("action"), userID
}

func writeAuditList(c *gin.Context, list func(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	resourceType, action, userID := auditFilters(c)

	logs, total, err := list(page, limit, resourceType, action, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data": logs,
		"pagination": gin.H{
			"page":       page,
			"limit":      limit,
			"total":      total,
			"totalPages": (total + int64(limit) - 1) / int64(limit),
		},
	})
}

func writeAuditCSV(c *gin.Context, export func(resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error)) {
	resourceType, action, userID := auditFilters(c)

	logs, err := export(resourceType, action, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", "attachment; filename=audit-log.csv")

	writer := csv.NewWriter(c.Writer)
	defer writer.Flush()

	// Write header
	writer.Write([]string{"Timestamp", "Username", "Action", "Resource Type", "Resource Name", "Resource ID", "IP Address", "Details"})

	for _, log := range logs {
		resourceID := ""
		if log.ResourceID != nil {
			resourceID = log.ResourceID.String()
		}

		details := ""
		if log.Details != nil {
			detailBytes, err := log.Details.Value()
			if err == nil && detailBytes != nil {
				if b, ok := detailBytes.([]byte); ok {
					details = string(b)
				}
			}
		}

		writer.Write([]string{
			log.CreatedAt.Format("2006-01-02T15:04:05Z"),
			log.Username,
			log.Action,
			log.ResourceType,
			log.ResourceName,
			resourceID,
			log.IPAddress,
			details,
		})
	}
}

func cleanUpAudit(c *gin.Context, cleanup func(days int) (int64, error)) {
	var req struct {
		Days int `json:"days" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body, 'days' field is required"})
		return
	}

	if req.Days < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days must be at least 1"})
		return
	}

	deleted, err := cleanup(req.Days)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"deleted": deleted,
		"message": fmt.Sprintf("Deleted %d audit logs older than %d days", deleted, req.Days),
	})
}
