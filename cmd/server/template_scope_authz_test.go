package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

const templateScopedPrefix = "/api/v1/projects/:projectId/domain-templates/:domainTemplateId"

// An admin of project A who knows the ID of project B's template gets 404 on
// every template route of project A's URL, reads and writes alike, and no
// handler runs (handlers in the fixture are zero-valued and would panic). The
// routes come from the real router, so a new one is covered without editing
// this test.
func TestTemplateScopedRoutes_TemplateOfAnotherProjectIs404(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.asProjectAdmin()
	foreign := uuid.New()
	f.templateRepo.On("GetByID", foreign).Return(&models.DomainTemplate{ID: foreign, ProjectID: uuid.New()}, nil)

	checked := 0
	for _, r := range f.router.Routes() {
		if r.Path != templateScopedPrefix && !strings.HasPrefix(r.Path, templateScopedPrefix+"/") {
			continue
		}
		checked++
		path := strings.TrimPrefix(r.Path, "/api/v1/projects/:projectId")
		w := f.do(r.Method, fill(path, map[string]string{"domainTemplateId": foreign.String()}), `{}`)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s %s", r.Method, path)
	}
	assert.GreaterOrEqual(t, checked, 7, "template routes not found; did the prefix change?")
}
