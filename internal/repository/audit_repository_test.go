package repository_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Sign-ins belong to no project, so their entries have none.
func TestAuditLogRepository_Create_WithoutProject(t *testing.T) {
	db := signInTx(t)
	userID := signInUser(t, db, "audit@example.com", nil)
	entry := &models.AuditLog{
		ID: uuid.New(), UserID: &userID, Username: "ana", Action: "sign_in",
		ResourceType: "user", ResourceID: &userID, ResourceName: "ana",
		Details:   models.AuditDetails{"method": "jwt", "provider": "Teleport"},
		IPAddress: "192.0.2.7", UserAgent: "test-agent",
	}

	require.NoError(t, repository.NewAuditLogRepository(db).Create(entry))

	var stored models.AuditLog
	require.NoError(t, db.First(&stored, "id = ?", entry.ID).Error)
	assert.Nil(t, stored.ProjectID)
	assert.Equal(t, &userID, stored.UserID)
	assert.Equal(t, entry.Details, stored.Details)
}
