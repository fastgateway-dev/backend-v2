package services_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// envoyProxyUpdater answers UpdateEnvoyProxy only; any other cluster call
// panics on the nil interface.
type envoyProxyUpdater struct {
	services.GatewayClassApplier
	err   error
	calls int
}

func (u *envoyProxyUpdater) UpdateEnvoyProxy(context.Context, uuid.UUID, *kubernetes.EnvoyProxyConfig) error {
	u.calls++
	return u.err
}

func templateForUpdate() *models.DomainTemplate {
	return &models.DomainTemplate{ID: uuid.New(), ProjectID: uuid.New(), Name: "tmpl", Listeners: previewListeners}
}

func TestDomainTemplateService_Update_ClusterFailureSavesNothing(t *testing.T) {
	dtRepo := new(mocks.MockDomainTemplateRepository)
	cause := errors.New("EnvoyProxy is invalid")
	k8s := &envoyProxyUpdater{err: cause}
	svc := services.NewDomainTemplateService(dtRepo, nil, nil, k8s, nil, services.NoModules{})
	dt := templateForUpdate()
	dtRepo.On("GetByID", dt.ID).Return(dt, nil)

	_, err := svc.Update(dt.ID, &services.UpdateDomainTemplateInput{Annotations: map[string]string{"a": "b"}})

	require.ErrorIs(t, err, services.ErrTemplateNotApplied)
	assert.ErrorIs(t, err, cause)
	dtRepo.AssertNotCalled(t, "Update", mock.Anything)
}

func TestDomainTemplateService_Update_SavesOnceTheClusterAccepted(t *testing.T) {
	dtRepo := new(mocks.MockDomainTemplateRepository)
	k8s := &envoyProxyUpdater{}
	svc := services.NewDomainTemplateService(dtRepo, nil, nil, k8s, nil, services.NoModules{})
	dt := templateForUpdate()
	dtRepo.On("GetByID", dt.ID).Return(dt, nil)
	dtRepo.On("Update", dt).Return(nil)

	got, err := svc.Update(dt.ID, &services.UpdateDomainTemplateInput{Annotations: map[string]string{"a": "b"}})

	require.NoError(t, err)
	assert.Equal(t, models.Annotations{"a": "b"}, got.Annotations)
	assert.Equal(t, 1, k8s.calls)
	dtRepo.AssertExpectations(t)
}

// A change that isn't in the EnvoyProxy must work while the cluster is down.
func TestDomainTemplateService_Update_DescriptionNeedsNoCluster(t *testing.T) {
	dtRepo := new(mocks.MockDomainTemplateRepository)
	k8s := &envoyProxyUpdater{err: errors.New("cluster down")}
	svc := services.NewDomainTemplateService(dtRepo, nil, nil, k8s, nil, services.NoModules{})
	dt := templateForUpdate()
	dtRepo.On("GetByID", dt.ID).Return(dt, nil)
	dtRepo.On("Update", dt).Return(nil)

	_, err := svc.Update(dt.ID, &services.UpdateDomainTemplateInput{Description: "new"})

	require.NoError(t, err)
	assert.Zero(t, k8s.calls)
}
