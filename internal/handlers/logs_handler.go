package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/accesslog"
	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// LogsHandler serves access logs for the route and domain pages.
type LogsHandler struct {
	logs  LogsServiceInterface
	perms *middleware.PermissionChecker
	audit AuditServiceInterface
}

// NewLogsHandler returns a LogsHandler.
func NewLogsHandler(logs LogsServiceInterface, perms *middleware.PermissionChecker, audit AuditServiceInterface) *LogsHandler {
	return &LogsHandler{logs: logs, perms: perms, audit: audit}
}

// TestConnection checks the project's log settings.
// POST /projects/:projectId/logs/test-connection
func (h *LogsHandler) TestConnection(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	res, err := h.logs.TestConnection(c.Request.Context(), projectID)
	if err != nil {
		writeLogsError(c, err, true)
		return
	}
	c.JSON(http.StatusOK, res)
}

// GetRouteLogs returns the requests of a route.
// GET /projects/:projectId/routes/:routeId/logs
func (h *LogsHandler) GetRouteLogs(c *gin.Context) { h.get(c, "route", "routeId") }

// GetDomainLogs returns the requests for a domain.
// GET /projects/:projectId/domains/:domainId/logs
func (h *LogsHandler) GetDomainLogs(c *gin.Context) { h.get(c, "domain", "domainId") }

func (h *LogsHandler) get(c *gin.Context, page, param string) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	id, err := uuid.Parse(c.Param(param))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid " + page + " ID"})
		return
	}
	user := middleware.GetCurrentUser(c)
	admin := user != nil && (middleware.IsOwner(user) || h.perms.IsProjectAdmin(projectID, user.ID))

	req := services.LogsRequest{
		Range:  c.DefaultQuery("range", "15m"),
		Cursor: c.Query("cursor"),
		Filters: accesslog.Filters{
			Status: c.Query("status"), Method: c.Query("method"), Path: c.Query("path"), RequestID: c.Query("requestId"),
		},
		Reveal: c.Query("reveal") == "true",
	}
	for name, out := range map[string]**time.Time{"start": &req.Start, "end": &req.End} {
		if v := c.Query(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "message": name + " must be a time such as 2027-01-01T14:05:00Z"})
				return
			}
			*out = &t
		}
	}
	if req.Reveal && !admin {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only project admins can show hidden values"})
		return
	}

	ctx := c.Request.Context()
	var res *services.LogsResult
	if page == "route" {
		res, err = h.logs.RouteLogs(ctx, projectID, id, req)
	} else {
		res, err = h.logs.DomainLogs(ctx, projectID, id, req)
	}
	if err != nil {
		writeLogsError(c, err, admin)
		return
	}

	if req.Reveal && res.Configured {
		details := middleware.AuditDetails(c)
		details["page"] = page
		details["entries"] = len(res.Entries)
		// What was really searched: with a cursor, it is not what was asked for.
		details["start"], details["end"] = res.Start.UTC().Format(time.RFC3339), res.End.UTC().Format(time.RFC3339)
		details["olderPage"] = req.Cursor != ""
		// The text of a path filter can itself be a secret.
		details["pathFilter"] = req.Filters.Path != ""
		if err := h.audit.LogAction(&projectID, user, "reveal", "access_logs", &id, page+" access logs", details, c.ClientIP(), c.Request.UserAgent()); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "audit_failed", "message": "Values can't be shown because this could not be recorded in the audit log"})
			return
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, res)
}

// writeLogsError answers with a code for the page to explain. Only admins get
// the log system's own words, which can contain its address.
func writeLogsError(c *gin.Context, err error, admin bool) {
	status, code, message := http.StatusInternalServerError, "internal", "Access logs could not be loaded"
	for _, k := range []struct {
		err    error
		status int
		code   string
	}{
		{services.ErrRouteNotFound, http.StatusNotFound, "not_found"},
		{services.ErrDomainNotFound, http.StatusNotFound, "not_found"},
		{services.ErrInvalidLogsRequest, http.StatusBadRequest, "invalid_request"},
		{services.ErrLogsNotAvailableForL4, http.StatusBadRequest, "logs_unavailable"},
		{services.ErrTooManyLogQueries, http.StatusTooManyRequests, "busy"},
		{accesslog.ErrAuth, http.StatusBadGateway, "logs_auth"},
		{accesslog.ErrUnreachable, http.StatusBadGateway, "logs_unreachable"},
		{accesslog.ErrTimeout, http.StatusGatewayTimeout, "logs_timeout"},
		{accesslog.ErrTooLarge, http.StatusBadGateway, "logs_too_large"},
		{accesslog.ErrRejected, http.StatusBadGateway, "logs_rejected"},
	} {
		if errors.Is(err, k.err) {
			status, code, message = k.status, k.code, k.err.Error()
			if k.err == services.ErrInvalidLogsRequest {
				message = err.Error()
			}
			break
		}
	}
	body := gin.H{"error": code, "message": message}
	var upstream *accesslog.Error
	if admin && errors.As(err, &upstream) {
		body["detail"] = upstream.Detail
	}
	if status == http.StatusInternalServerError {
		_ = c.Error(err)
	}
	c.JSON(status, body)
}
