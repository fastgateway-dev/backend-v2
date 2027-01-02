package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// An admin of project A who knows the ID of project B's resource gets 404 on
// every route of that resource under project A's URL, reads and writes alike,
// and no handler runs (handlers in the fixture are zero-valued and would
// panic). The routes come from the real router, so a new one is covered
// without editing this test.
func TestProjectScopedRoutes_ResourceOfAnotherProjectIs404(t *testing.T) {
	foreign, otherProject := uuid.New(), uuid.New()
	for prefix, tc := range map[string]struct {
		minRoutes int
		found     func(f *projectRouteFixture)
	}{
		"/domain-templates/:domainTemplateId": {10, func(f *projectRouteFixture) {
			f.templateRepo.On("GetByID", foreign).Return(&models.DomainTemplate{ID: foreign, ProjectID: otherProject}, nil)
		}},
		"/namespaces/:namespaceId": {4, func(f *projectRouteFixture) {
			f.namespaceRepo.On("GetByID", foreign).Return(&models.ProjectNamespace{ID: foreign, ProjectID: otherProject}, nil)
		}},
		"/presets/:presetId": {3, func(f *projectRouteFixture) {
			f.presetRepo.On("GetByID", foreign).Return(&models.PermissionPreset{ID: foreign, ProjectID: otherProject}, nil)
		}},
		"/approvals/:approvalId": {8, func(f *projectRouteFixture) {
			f.approvalRepo.On("GetByID", foreign).Return(&models.Approval{ID: foreign, ProjectID: otherProject}, nil)
		}},
		"/client-approvals/:approvalId": {3, func(f *projectRouteFixture) {
			f.approvalRepo.On("GetByID", foreign).Return(&models.Approval{ID: foreign, ProjectID: otherProject}, nil)
		}},
	} {
		t.Run(prefix, func(t *testing.T) {
			f := newProjectRouteFixture(t)
			f.asProjectAdmin()
			tc.found(f)

			param := prefix[strings.LastIndex(prefix, ":")+1:]
			checked := 0
			for _, r := range f.router.Routes() {
				path := strings.TrimPrefix(r.Path, "/api/v1/projects/:projectId")
				if path != prefix && !strings.HasPrefix(path, prefix+"/") {
					continue
				}
				checked++
				w := f.do(r.Method, fill(path, map[string]string{param: foreign.String(), "stageId": uuid.NewString()}), `{}`)
				assert.Equal(t, http.StatusNotFound, w.Code, "%s %s", r.Method, path)
			}
			assert.GreaterOrEqual(t, checked, tc.minRoutes, "routes not found; did the prefix change?")
		})
	}
}

// Someone who manages domains sees a template's modules. Only an owner or a
// project admin may stop one or allow it again.
func TestDynamicModuleRoutes_OnlyAdminsChange(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.projectRepo.On("IsAdmin", f.projectID, mock.Anything).Return(false, nil)
	f.teamRepo.On("HasPermissionInProject", f.projectID, mock.Anything, models.PermDomainDelete).Return(true, nil)
	template := uuid.New()
	f.templateRepo.On("GetByID", template).Return(&models.DomainTemplate{ID: template, ProjectID: f.projectID}, nil)
	path := "/domain-templates/" + template.String() + "/dynamic-modules"
	for _, action := range []string{"stop", "allow"} {
		assert.Equal(t, http.StatusForbidden, f.do(http.MethodPost, path+"/"+strings.Repeat("a", 64)+"/"+action, "").Code, action)
	}
	assert.NotEqual(t, http.StatusForbidden, f.do(http.MethodGet, path, "").Code)
}
