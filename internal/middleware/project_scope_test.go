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

func TestRequireTemplateScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	project, template := uuid.New(), uuid.New()
	own := &models.DomainTemplate{ID: template, ProjectID: project}
	foreign := &models.DomainTemplate{ID: template, ProjectID: uuid.New()}
	base := "/projects/" + project.String() + "/domain-templates"

	for name, tc := range map[string]struct {
		path  string
		found *models.DomainTemplate
		err   error
		want  int
	}{
		"list has no template ID": {path: base, want: http.StatusOK},
		"own template":            {path: base + "/" + template.String(), found: own, want: http.StatusOK},
		"another project's":       {path: base + "/" + template.String(), found: foreign, want: http.StatusNotFound},
		"unknown":                 {path: base + "/" + template.String(), err: gorm.ErrRecordNotFound, want: http.StatusNotFound},
		"database down":           {path: base + "/" + template.String(), err: errors.New("db down"), want: http.StatusInternalServerError},
		"invalid template ID":     {path: base + "/nope", want: http.StatusBadRequest},
		"invalid project ID":      {path: "/projects/nope/domain-templates/" + template.String(), want: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			templates := new(mocks.MockDomainTemplateRepository)
			if tc.found != nil || tc.err != nil {
				templates.On("GetByID", template).Return(tc.found, tc.err)
			}
			reached := false
			ok := func(c *gin.Context) { reached = true; c.Status(http.StatusOK) }
			r := gin.New()
			g := r.Group("/projects/:projectId/domain-templates")
			g.Use(RequireTemplateScope(templates))
			g.GET("", ok)
			g.GET("/:domainTemplateId", ok)

			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))

			assert.Equal(t, tc.want, w.Code)
			assert.Equal(t, tc.want == http.StatusOK, reached)
		})
	}
}
