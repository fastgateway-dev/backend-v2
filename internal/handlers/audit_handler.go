package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Page sizes of the audit log lists.
const (
	defaultAuditLimit = 20
	maxAuditLimit     = 100
	// Far past any real log, and small enough that the offset cannot overflow.
	maxAuditPage = math.MaxInt32
	// A hundred years. Postgres cannot subtract a few million days from now.
	maxAuditCleanupDays = 36500
)

// AuditHandler handles audit log endpoints
type AuditHandler struct {
	auditService AuditServiceInterface
}

// NewAuditHandler creates a new audit handler
func NewAuditHandler(auditService AuditServiceInterface) *AuditHandler {
	if auditService == nil {
		panic("handlers.NewAuditHandler: missing required dependency: AuditService")
	}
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

	h.cleanUp(c, &projectID, func(days int) (int64, error) {
		return h.auditService.CleanupOlderThan(projectID, days)
	})
}

// CleanupSystem deletes audit logs without a project that are older than the
// specified number of days
func (h *AuditHandler) CleanupSystem(c *gin.Context) {
	h.cleanUp(c, nil, h.auditService.CleanupSystemOlderThan)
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

// auditPaging reads the page and the page size, and keeps both in bounds.
func auditPaging(c *gin.Context) (page, limit int) {
	page = min(positiveQuery(c, "page", 1), maxAuditPage)
	return page, min(positiveQuery(c, "limit", defaultAuditLimit), maxAuditLimit)
}

// positiveQuery reads a number of at least 1, or gives fallback. A number too
// large for an int is still a large number, so Atoi's largest int stands.
func positiveQuery(c *gin.Context, name string, fallback int) int {
	n, err := strconv.Atoi(c.Query(name))
	if (err != nil && !errors.Is(err, strconv.ErrRange)) || n < 1 {
		return fallback
	}
	return n
}

// csvText keeps a spreadsheet from running a cell as a formula. It is for the
// cells whose text comes from people or from outside.
func csvText(s string) string {
	if s != "" && strings.IndexByte("=+-@\t\r", s[0]) >= 0 {
		return "'" + s
	}
	return s
}

func writeAuditList(c *gin.Context, list func(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)) {
	page, limit := auditPaging(c)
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

	for _, entry := range logs {
		resourceID := ""
		if entry.ResourceID != nil {
			resourceID = entry.ResourceID.String()
		}

		details := ""
		if entry.Details != nil {
			detailBytes, err := entry.Details.Value()
			if err == nil && detailBytes != nil {
				if b, ok := detailBytes.([]byte); ok {
					details = string(b)
				}
			}
		}

		writer.Write([]string{
			entry.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			csvText(entry.Username),
			csvText(entry.Action),
			csvText(entry.ResourceType),
			csvText(entry.ResourceName),
			resourceID,
			entry.IPAddress,
			csvText(details),
		})
	}
}

// cleanUp deletes old entries and records that in the log it cleaned: the log of
// projectID, or the system log when that is nil. The new entry is written after
// the delete, so the call cannot remove it.
func (h *AuditHandler) cleanUp(c *gin.Context, projectID *uuid.UUID, cleanup func(days int) (int64, error)) {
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

	if req.Days > maxAuditCleanupDays {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("days must be at most %d", maxAuditCleanupDays)})
		return
	}

	deleted, err := cleanup(req.Days)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// The entries are gone, so a failed audit write is only logged.
	err = h.auditService.LogAction(projectID, middleware.GetCurrentUser(c), "delete", "audit_log", nil, "",
		models.AuditDetails{"days": req.Days, "deleted": deleted}, c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		log.Printf("Failed to write the audit entry of an audit log clean-up: %v", err)
	}

	c.JSON(http.StatusOK, gin.H{
		"deleted": deleted,
		"message": fmt.Sprintf("Deleted %d audit logs older than %d days", deleted, req.Days),
	})
}
