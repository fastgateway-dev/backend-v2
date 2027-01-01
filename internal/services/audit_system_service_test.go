package services_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuditService_System(t *testing.T) {
	repo := mocks.NewMockAuditLogRepository(t)
	svc := services.NewAuditService(repo)
	userID := uuid.New()
	logs := []models.AuditLog{{ID: uuid.New()}}

	repo.On("ListSystem", 2, 10, "user", "sign_in", &userID).Return(logs, int64(11), nil).Once()
	listed, total, err := svc.ListSystem(2, 10, "user", "sign_in", &userID)
	require.NoError(t, err)
	assert.Equal(t, logs, listed)
	assert.Equal(t, int64(11), total)

	repo.On("ExportSystem", "user", "sign_in", &userID).Return(logs, nil).Once()
	exported, err := svc.ExportSystem("user", "sign_in", &userID)
	require.NoError(t, err)
	assert.Equal(t, logs, exported)

	repo.On("DeleteSystemOlderThan", 30).Return(int64(3), nil).Once()
	deleted, err := svc.CleanupSystemOlderThan(30)
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
}

func TestNewAuditService_PanicsWithoutItsRepository(t *testing.T) {
	assert.PanicsWithValue(t, "services.NewAuditService: missing required dependency: AuditLogRepository",
		func() { services.NewAuditService(nil) })
}
