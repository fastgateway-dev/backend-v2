package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const domainScopedPrefix = "/api/v1/projects/:projectId/domains/:domainId"

// domainScopedRoutes lists every registered route under
// /projects/:projectId/domains/:domainId, taken from the real router so a new
// route is covered without editing this test.
func domainScopedRoutes(t *testing.T, f *projectRouteFixture) []projectRoute {
	t.Helper()
	var out []projectRoute
	for _, r := range f.router.Routes() {
		if r.Path == domainScopedPrefix || strings.HasPrefix(r.Path, domainScopedPrefix+"/") {
			out = append(out, projectRoute{method: r.Method, path: strings.TrimPrefix(r.Path, "/api/v1/projects/:projectId")})
		}
	}
	require.NotEmpty(t, out, "no domain-scoped routes found; did the prefix change?")
	return out
}

// fill replaces the path parameters after :projectId with concrete IDs.
func fill(path string, ids map[string]string) string {
	for param, id := range ids {
		path = strings.ReplaceAll(path, ":"+param, id)
	}
	return path
}

// A member of project A who knows the ID of project B's domain gets 404 on
// every domain-scoped route of project A's URL, reads and writes alike, and no
// handler runs (handlers in the fixture are zero-valued and would panic).
func TestDomainScopedRoutes_DomainOfAnotherProjectIs404(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.asProjectAdmin()
	foreign := uuid.New()
	f.domainRepo.On("GetByID", foreign).Return(&models.Domain{ID: foreign, ProjectID: uuid.New()}, nil)

	ids := map[string]string{
		"domainId": foreign.String(), "routeId": uuid.NewString(), "attachmentId": uuid.NewString(),
		"caId": "ca-1", "version": "1",
	}
	for _, r := range domainScopedRoutes(t, f) {
		w := f.do(r.method, fill(r.path, ids), `{}`)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s %s", r.method, r.path)
	}
	f.routeRepo.AssertNotCalled(t, "GetByID")
}

// With the project's own domain in the URL, a route that belongs to another
// domain (in this or any project) is 404 on every route-scoped path.
func TestDomainScopedRoutes_RouteOfAnotherDomainIs404(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.asProjectAdmin()
	own, route, otherDomain := uuid.New(), uuid.New(), uuid.New()
	f.domainRepo.On("GetByID", own).Return(&models.Domain{ID: own, ProjectID: f.projectID}, nil)
	f.routeRepo.On("GetByID", route).Return(&models.Route{ID: route, DomainID: &otherDomain}, nil)

	ids := map[string]string{
		"domainId": own.String(), "routeId": route.String(), "attachmentId": uuid.NewString(), "version": "1",
	}
	checked := 0
	for _, r := range domainScopedRoutes(t, f) {
		if !strings.Contains(r.path, ":routeId") {
			continue
		}
		checked++
		w := f.do(r.method, fill(r.path, ids), `{}`)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s %s", r.method, r.path)
	}
	assert.NotZero(t, checked, "no route-scoped paths found")
	f.attachmentRepo.AssertNotCalled(t, "GetByID")
}

// An attachment of another route cannot be detached through this route's URL.
func TestDomainScopedRoutes_AttachmentOfAnotherRouteIs404(t *testing.T) {
	f := newProjectRouteFixture(t)
	f.asProjectAdmin()
	own, route, attachment := uuid.New(), uuid.New(), uuid.New()
	f.domainRepo.On("GetByID", own).Return(&models.Domain{ID: own, ProjectID: f.projectID}, nil)
	f.routeRepo.On("GetByID", route).Return(&models.Route{ID: route, DomainID: &own}, nil)
	f.attachmentRepo.On("GetByID", attachment).Return(&models.ClientRouteAttachment{ID: attachment, RouteID: uuid.New()}, nil)

	path := "/domains/" + own.String() + "/routes/" + route.String() + "/clients/" + attachment.String() + "/detach"
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodPost, path, `{}`).Code)
}
