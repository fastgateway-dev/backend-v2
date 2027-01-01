package services_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestProjectService_Update_MetricsLabelFilters(t *testing.T) {
	stored := models.Labels{"cluster": "prod"}
	for name, tc := range map[string]struct {
		input *models.Labels
		want  models.Labels
	}{
		"left out keeps it": {nil, stored},
		"replaces it":       {&models.Labels{"region": "eu"}, models.Labels{"region": "eu"}},
		"empty clears it":   {&models.Labels{}, models.Labels{}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, repo := newTestProjectService()
			p := apiTokenProject(uuid.New())
			p.MetricsLabelFilters = stored
			repo.On("GetByID", p.ID).Return(p, nil)
			repo.On("Update", mock.Anything).Return(nil)
			got, err := svc.Update(p.ID, &services.UpdateProjectInput{MetricsLabelFilters: tc.input})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.MetricsLabelFilters)
		})
	}
}

func TestProjectService_Update_InvalidMetricsLabelFilterIsNotSaved(t *testing.T) {
	svc, repo := newTestProjectService()
	p := apiTokenProject(uuid.New())
	repo.On("GetByID", p.ID).Return(p, nil)
	_, err := svc.Update(p.ID, &services.UpdateProjectInput{MetricsLabelFilters: &models.Labels{`x"} or up{a="`: "b"}})
	require.ErrorIs(t, err, services.ErrInvalidMetricsLabelFilter)
	repo.AssertNotCalled(t, "Update", mock.Anything)
}
