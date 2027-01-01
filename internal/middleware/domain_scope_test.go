package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
)

type scopeFixture struct {
	domains     *mocks.MockDomainRepository
	routes      *mocks.MockRouteRepository
	attachments *mocks.MockClientAttachmentRepository
	router      *gin.Engine
	reached     bool
}

// newScopeFixture mounts RequireDomainScope the way setupRouter does: on the
// project's domains group, in front of domain, route and attachment paths.
func newScopeFixture() *scopeFixture {
	gin.SetMode(gin.TestMode)
	f := &scopeFixture{
		domains:     new(mocks.MockDomainRepository),
		routes:      new(mocks.MockRouteRepository),
		attachments: new(mocks.MockClientAttachmentRepository),
	}
	r := gin.New()
	g := r.Group("/projects/:projectId/domains")
	g.Use(RequireDomainScope(f.domains, f.routes, f.attachments))
	ok := func(c *gin.Context) { f.reached = true; c.Status(http.StatusOK) }
	g.GET("", ok)
	g.GET("/tls-secrets", ok)
	g.GET("/:domainId", ok)
	g.GET("/:domainId/routes/:routeId", ok)
	g.POST("/:domainId/routes/:routeId/clients/:attachmentId/detach", ok)
	f.router = r
	return f
}

func (f *scopeFixture) do(method, path string) int {
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code
}

func TestRequireDomainScope_NoDomainParamPassesThrough(t *testing.T) {
	f := newScopeFixture()
	p := uuid.New()
	assert.Equal(t, http.StatusOK, f.do(http.MethodGet, "/projects/"+p.String()+"/domains"))
	assert.Equal(t, http.StatusOK, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/tls-secrets"))
	f.domains.AssertNotCalled(t, "GetByID")
}

func TestRequireDomainScope_DomainInProjectPasses(t *testing.T) {
	f := newScopeFixture()
	p, d := uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	assert.Equal(t, http.StatusOK, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()))
	assert.True(t, f.reached)
}

func TestRequireDomainScope_DomainOfAnotherProjectIs404(t *testing.T) {
	f := newScopeFixture()
	p, d := uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: uuid.New()}, nil)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_UnknownDomainIs404(t *testing.T) {
	f := newScopeFixture()
	p, d := uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(nil, gorm.ErrRecordNotFound)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_DomainLookupErrorIs500(t *testing.T) {
	f := newScopeFixture()
	p, d := uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(nil, errors.New("db down"))
	assert.Equal(t, http.StatusInternalServerError, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_InvalidIDsAre400(t *testing.T) {
	f := newScopeFixture()
	p, d := uuid.New(), uuid.New()
	assert.Equal(t, http.StatusBadRequest, f.do(http.MethodGet, "/projects/not-a-uuid/domains/"+d.String()))
	assert.Equal(t, http.StatusBadRequest, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/not-a-uuid"))
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	assert.Equal(t, http.StatusBadRequest, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()+"/routes/not-a-uuid"))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_RouteOfAnotherDomainIs404(t *testing.T) {
	f := newScopeFixture()
	p, d, r := uuid.New(), uuid.New(), uuid.New()
	other := uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(&models.Route{ID: r, DomainID: &other}, nil)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()+"/routes/"+r.String()))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_StreamRouteUnderDomainIs404(t *testing.T) {
	f := newScopeFixture()
	p, d, r := uuid.New(), uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(&models.Route{ID: r, DomainID: nil}, nil)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()+"/routes/"+r.String()))
}

func TestRequireDomainScope_UnknownRouteIs404(t *testing.T) {
	f := newScopeFixture()
	p, d, r := uuid.New(), uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(nil, gorm.ErrRecordNotFound)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()+"/routes/"+r.String()))
}

func TestRequireDomainScope_RouteInDomainPasses(t *testing.T) {
	f := newScopeFixture()
	p, d, r := uuid.New(), uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(&models.Route{ID: r, DomainID: &d}, nil)
	assert.Equal(t, http.StatusOK, f.do(http.MethodGet, "/projects/"+p.String()+"/domains/"+d.String()+"/routes/"+r.String()))
	assert.True(t, f.reached)
}

func TestRequireDomainScope_AttachmentOfAnotherRouteIs404(t *testing.T) {
	f := newScopeFixture()
	p, d, r, a := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(&models.Route{ID: r, DomainID: &d}, nil)
	f.attachments.On("GetByID", a).Return(&models.ClientRouteAttachment{ID: a, RouteID: uuid.New()}, nil)
	path := "/projects/" + p.String() + "/domains/" + d.String() + "/routes/" + r.String() + "/clients/" + a.String() + "/detach"
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodPost, path))
	assert.False(t, f.reached)
}

func TestRequireDomainScope_AttachmentOfRoutePasses(t *testing.T) {
	f := newScopeFixture()
	p, d, r, a := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.domains.On("GetByID", d).Return(&models.Domain{ID: d, ProjectID: p}, nil)
	f.routes.On("GetByID", r).Return(&models.Route{ID: r, DomainID: &d}, nil)
	f.attachments.On("GetByID", a).Return(&models.ClientRouteAttachment{ID: a, RouteID: r}, nil)
	path := "/projects/" + p.String() + "/domains/" + d.String() + "/routes/" + r.String() + "/clients/" + a.String() + "/detach"
	assert.Equal(t, http.StatusOK, f.do(http.MethodPost, path))
	assert.True(t, f.reached)
}
