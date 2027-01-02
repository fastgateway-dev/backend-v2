package handlers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func TestDynamicModuleHandler_StopAndAllow(t *testing.T) {
	sha := strings.Repeat("a", 64)
	urls := []string{"https://example.com/a.so"}
	// Someone who closes the tab must not leave it half done.
	closed, cancel := context.WithCancel(context.Background())
	cancel()
	keepsRunning := mock.MatchedBy(func(ctx context.Context) bool { return ctx.Err() == nil })
	for name, tc := range map[string]struct {
		err      error
		status   int
		audit    string // "", "done" or "incomplete"
		inAnswer string
	}{
		"done":            {nil, http.StatusNoContent, "done", ""},
		"policies failed": {fmt.Errorf("x: %w", &services.PoliciesFailedError{Policies: []string{"apps/r1"}, Err: errors.New("down")}), http.StatusBadGateway, "incomplete", `"policies":["apps/r1"]`},
		"can't list":      {&services.PoliciesFailedError{Err: errors.New("down")}, http.StatusBadGateway, "incomplete", `"policies":[]`},
		"gateway failed":  {fmt.Errorf("%w: down", services.ErrGatewayNotUpdated), http.StatusBadGateway, "incomplete", "down"},
		"unknown":         {services.ErrModuleNotFound, http.StatusNotFound, "", ""},
		"busy":            {repository.ErrTemplateBusy, http.StatusConflict, "", ""},
		"no room":         {services.ErrTooManyModules, http.StatusConflict, "", "16"},
		"database":        {assert.AnError, http.StatusInternalServerError, "", ""},
	} {
		for _, action := range []string{"stop", "allow"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				user := &models.User{ID: uuid.New(), Username: "ada"}
				project, template := uuid.New(), &models.DomainTemplate{ID: uuid.New(), Name: "edge"}
				modules, templates, audit := mocks.NewMockTemplateModuleManager(t), mocks.NewMockTemplateReader(t), mocks.NewMockAuditService(t)
				templates.On("GetByID", template.ID).Return(template, nil)
				if action == "stop" {
					modules.On("Stop", keepsRunning, template.ID, sha, user.ID).Return(urls, tc.err)
				} else {
					modules.On("Allow", keepsRunning, template.ID, sha).Return(urls, tc.err)
				}
				if tc.audit != "" {
					audit.On("LogAction", &project, user, action, "dynamicmodule", &template.ID, sha, mock.MatchedBy(func(d models.AuditDetails) bool {
						_, incomplete := d["incomplete"]
						return d["sha256"] == sha && d["domainTemplate"] == "edge" && assert.ObjectsAreEqual(urls, d["urls"]) && incomplete == (tc.audit == "incomplete")
					}), mock.Anything, mock.Anything).Return(nil)
				}
				r := gin.New()
				r.Use(func(c *gin.Context) { c.Set("user", user) })
				h := handlers.NewDynamicModuleHandler(modules, templates, audit)
				r.POST("/p/:projectId/t/:domainTemplateId/:sha256/stop", h.Stop)
				r.POST("/p/:projectId/t/:domainTemplateId/:sha256/allow", h.Allow)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/p/%s/t/%s/%s/%s", project, template.ID, sha, action), nil).WithContext(closed))
				assert.Equal(t, tc.status, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), tc.inAnswer)
			})
		}
	}
}

func TestDynamicModuleHandler_BadChecksum(t *testing.T) {
	h := handlers.NewDynamicModuleHandler(mocks.NewMockTemplateModuleManager(t), mocks.NewMockTemplateReader(t), mocks.NewMockAuditService(t))
	r := gin.New()
	r.POST("/p/:projectId/t/:domainTemplateId/:sha256/stop", h.Stop)
	for _, sha := range []string{"abc", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/p/"+uuid.NewString()+"/t/"+uuid.NewString()+"/"+sha+"/stop", nil))
		assert.Equal(t, http.StatusBadRequest, w.Code, sha)
	}
}

func TestDynamicModuleHandler_List(t *testing.T) {
	id := uuid.New()
	modules := mocks.NewMockTemplateModuleManager(t)
	modules.On("List", id).Return([]services.TemplateModule{{URL: "https://example.com/a.so", SHA256: "aa", Routes: []services.ModuleUser{}, Domains: []services.ModuleUser{}}}, nil)
	r := gin.New()
	r.GET("/t/:domainTemplateId", handlers.NewDynamicModuleHandler(modules, mocks.NewMockTemplateReader(t), mocks.NewMockAuditService(t)).List)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/t/"+id.String(), nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"data":[{"url":"https://example.com/a.so","sha256":"aa","stopped":false,"routes":[],"domains":[]}]}`, w.Body.String())
}
