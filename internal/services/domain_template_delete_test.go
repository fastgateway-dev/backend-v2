package services_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// templateObjectsDeleter answers the two deletes of a template; any other
// cluster call panics on the nil interface.
type templateObjectsDeleter struct {
	services.GatewayClassApplier
	classErr, proxyErr error
	deleted            []string
}

func (d *templateObjectsDeleter) DeleteGatewayClass(_ context.Context, _ uuid.UUID, name string) error {
	d.deleted = append(d.deleted, name)
	return d.classErr
}

func (d *templateObjectsDeleter) DeleteEnvoyProxy(_ context.Context, _ uuid.UUID, _, name string) error {
	d.deleted = append(d.deleted, name)
	return d.proxyErr
}

func TestDomainTemplateService_Delete_ClusterCleanup(t *testing.T) {
	down := errors.New("cluster down")
	for name, tc := range map[string]struct {
		class, proxy       string
		classErr, proxyErr error
		wantDeleted        []string
		wantErr            bool
	}{
		"both removed":           {class: "gc", proxy: "ep", wantDeleted: []string{"gc", "ep"}},
		"GatewayClass fails":     {class: "gc", proxy: "ep", classErr: down, wantDeleted: []string{"gc", "ep"}, wantErr: true},
		"EnvoyProxy fails":       {class: "gc", proxy: "ep", proxyErr: down, wantDeleted: []string{"gc", "ep"}, wantErr: true},
		"nothing in the cluster": {},
	} {
		t.Run(name, func(t *testing.T) {
			dtRepo, domainRepo := new(mocks.MockDomainTemplateRepository), new(mocks.MockDomainRepository)
			k8s := &templateObjectsDeleter{classErr: tc.classErr, proxyErr: tc.proxyErr}
			svc := services.NewDomainTemplateService(dtRepo, nil, domainRepo, k8s, nil, services.NoModules{})
			svc.SetPortSources(stubStreamCounter{}, nil)
			id := uuid.New()
			dtRepo.On("GetByID", id).Return(&models.DomainTemplate{ID: id, K8sGatewayClassName: tc.class, K8sEnvoyProxyName: tc.proxy}, nil)
			domainRepo.On("ListByTemplateID", id).Return([]models.Domain{}, nil)
			dtRepo.On("Delete", id).Return(nil).Maybe()

			err := svc.Delete(id)

			assert.Equal(t, tc.wantDeleted, k8s.deleted)
			if tc.wantErr {
				require.ErrorIs(t, err, services.ErrClusterCleanup)
				assert.ErrorIs(t, err, down)
				dtRepo.AssertNotCalled(t, "Delete", mock.Anything)
				return
			}
			require.NoError(t, err)
			dtRepo.AssertCalled(t, "Delete", id)
		})
	}
}
