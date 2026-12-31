package clients_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/cleanup"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services/clients"
	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// The client row is the only record of which API key and mTLS CA Secrets
// exist in which project clusters, so Delete keeps it when any of them could
// not be deleted (cleanup.ErrClusterCleanup -> 502) and the delete can be
// retried.

func newDeleteTestClientService(clientRepo *mocks.MockClientRepository, teamRepo *mocks.MockTeamRepository, k8s *mocks.MockKubernetesService) *clients.ClientService {
	attachmentRepo := new(mocks.MockClientAttachmentRepository)
	attachmentRepo.On("ListByClientID", mock.Anything).Return([]models.ClientRouteAttachment{}, nil).Maybe()
	return clients.NewClientService(clients.ClientServiceDeps{
		ClientRepo:           clientRepo,
		ClientIPRepo:         new(mocks.MockClientIPRepository),
		ClientHeaderRepo:     new(mocks.MockClientHeaderRepository),
		TeamRepo:             teamRepo,
		ClientAttachmentRepo: attachmentRepo,
		RouteRepo:            new(mocks.MockRouteRepository),
		K8sSecrets:           k8s,
		K8sAPIKeys:           k8s,
	})
}

func TestClientService_Delete_SecretFailureKeepsClient(t *testing.T) {
	clientRepo := new(mocks.MockClientRepository)
	teamRepo := new(mocks.MockTeamRepository)
	k8s := new(mocks.MockKubernetesService)
	svc := newDeleteTestClientService(clientRepo, teamRepo, k8s)

	id, teamID := uuid.New(), uuid.New()
	p1, p2 := uuid.New(), uuid.New()
	clientRepo.On("GetByID", id).Return(&models.Client{ID: id, TeamID: teamID, APIKeyEnabled: true, MTLSEnabled: true, MTLSCASecret: "ca-x"}, nil)
	teamRepo.On("ListTeamProjects", teamID).Return([]models.ProjectTeamRole{{ProjectID: p1}, {ProjectID: p2}}, nil)
	k8s.On("DeleteAPIKeySecret", mock.Anything, p1, id).Return(errors.New("p1 unreachable"))
	k8s.On("DeleteAPIKeySecret", mock.Anything, p2, id).Return(nil)
	k8s.On("DeleteSecret", mock.Anything, mock.Anything, kubernetes.FastGatewayNamespace, "ca-x").Return(nil)

	err := svc.Delete(context.Background(), id)

	require.ErrorIs(t, err, cleanup.ErrClusterCleanup)
	require.ErrorContains(t, err, "p1 unreachable")
	// Every project is still tried.
	k8s.AssertCalled(t, "DeleteAPIKeySecret", mock.Anything, p2, id)
	k8s.AssertNumberOfCalls(t, "DeleteSecret", 2)
	clientRepo.AssertNotCalled(t, "Delete", id)
}

func TestClientService_Delete_TeamProjectsErrorKeepsClient(t *testing.T) {
	clientRepo := new(mocks.MockClientRepository)
	teamRepo := new(mocks.MockTeamRepository)
	k8s := new(mocks.MockKubernetesService)
	svc := newDeleteTestClientService(clientRepo, teamRepo, k8s)

	id, teamID := uuid.New(), uuid.New()
	clientRepo.On("GetByID", id).Return(&models.Client{ID: id, TeamID: teamID, APIKeyEnabled: true}, nil)
	teamRepo.On("ListTeamProjects", teamID).Return(nil, errors.New("db down"))

	err := svc.Delete(context.Background(), id)

	// Not knowing the projects must not read as "no Secrets anywhere".
	require.ErrorIs(t, err, cleanup.ErrClusterCleanup)
	k8s.AssertNotCalled(t, "DeleteAPIKeySecret", mock.Anything, mock.Anything, mock.Anything)
	clientRepo.AssertNotCalled(t, "Delete", id)
}

func TestClientService_Delete_SecretsGoneDeletesClient(t *testing.T) {
	clientRepo := new(mocks.MockClientRepository)
	teamRepo := new(mocks.MockTeamRepository)
	k8s := new(mocks.MockKubernetesService)
	svc := newDeleteTestClientService(clientRepo, teamRepo, k8s)

	id, teamID, p1 := uuid.New(), uuid.New(), uuid.New()
	clientRepo.On("GetByID", id).Return(&models.Client{ID: id, TeamID: teamID, APIKeyEnabled: true}, nil)
	teamRepo.On("ListTeamProjects", teamID).Return([]models.ProjectTeamRole{{ProjectID: p1}}, nil)
	k8s.On("DeleteAPIKeySecret", mock.Anything, p1, id).Return(nil)
	clientRepo.On("Delete", id).Return(nil)

	require.NoError(t, svc.Delete(context.Background(), id))
	clientRepo.AssertExpectations(t)
}
