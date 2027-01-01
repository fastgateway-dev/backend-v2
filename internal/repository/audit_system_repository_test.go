package repository_test

import (
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// auditProject creates a project to attach entries to.
func auditProject(t *testing.T, db *gorm.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	require.NoError(t, db.Exec(`
		INSERT INTO projects (id, name, k8s_api_url, k8s_token_encrypted, created_by)
		VALUES (?, ?, '', '', ?)`,
		id, "audit-"+id.String(), signInUser(t, db, id.String()+"@example.com", nil)).Error)
	return id
}

// auditEntry stores an entry that is ageDays old.
func auditEntry(t *testing.T, db *gorm.DB, projectID *uuid.UUID, ageDays int, resourceType, action string, userID *uuid.UUID) uuid.UUID {
	t.Helper()
	entry := &models.AuditLog{
		ID: uuid.New(), ProjectID: projectID, UserID: userID, Username: "ana",
		Action: action, ResourceType: resourceType, IPAddress: "192.0.2.7",
		CreatedAt: time.Now().AddDate(0, 0, -ageDays),
	}
	require.NoError(t, repository.NewAuditLogRepository(db).Create(entry))
	return entry.ID
}

func auditIDs(logs []models.AuditLog) []uuid.UUID {
	ids := []uuid.UUID{}
	for _, log := range logs {
		ids = append(ids, log.ID)
	}
	return ids
}

func TestAuditLogRepository_System_ListsAndExportsOnlyEntriesWithoutProject(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewAuditLogRepository(db)
	project := auditProject(t, db)
	ana := signInUser(t, db, "ana@example.com", nil)
	kind := "test-" + uuid.NewString()

	older := auditEntry(t, db, nil, 2, kind, "sign_in", &ana)
	newer := auditEntry(t, db, nil, 1, kind, "update", nil)
	inProject := auditEntry(t, db, &project, 1, kind, "sign_in", &ana)

	for _, tc := range []struct {
		name         string
		resourceType string
		action       string
		userID       *uuid.UUID
		want         []uuid.UUID
	}{
		{"resource type", kind, "", nil, []uuid.UUID{newer, older}},
		{"action", kind, "update", nil, []uuid.UUID{newer}},
		{"user", "", "", &ana, []uuid.UUID{older}},
		{"all filters", kind, "sign_in", &ana, []uuid.UUID{older}},
		{"no match", kind, "delete", nil, []uuid.UUID{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs, total, err := repo.ListSystem(1, 20, tc.resourceType, tc.action, tc.userID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, auditIDs(logs))
			assert.Equal(t, int64(len(tc.want)), total)

			exported, err := repo.ExportSystem(tc.resourceType, tc.action, tc.userID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, auditIDs(exported))
		})
	}

	t.Run("pages", func(t *testing.T) {
		logs, total, err := repo.ListSystem(2, 1, kind, "", nil)
		require.NoError(t, err)
		assert.Equal(t, []uuid.UUID{older}, auditIDs(logs))
		assert.Equal(t, int64(2), total)
	})

	t.Run("no filter", func(t *testing.T) {
		logs, err := repo.ExportSystem("", "", nil)
		require.NoError(t, err)
		assert.Subset(t, auditIDs(logs), []uuid.UUID{older, newer})
		assert.NotContains(t, auditIDs(logs), inProject)
		for _, log := range logs {
			assert.Nil(t, log.ProjectID)
		}
	})
}

// A deleted project's entries lose their project, so only the system log can
// show them.
func TestAuditLogRepository_System_IncludesEntriesOfDeletedProjects(t *testing.T) {
	db := signInTx(t)
	project := auditProject(t, db)
	kind := "test-" + uuid.NewString()
	id := auditEntry(t, db, &project, 1, kind, "create", nil)

	require.NoError(t, db.Exec(`DELETE FROM projects WHERE id = ?`, project).Error)

	logs, err := repository.NewAuditLogRepository(db).ExportSystem(kind, "", nil)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{id}, auditIDs(logs))
}

// A project ID that was never set must not widen a project call to every
// project or to the system log.
func TestAuditLogRepository_ZeroProjectIDMatchesNothing(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewAuditLogRepository(db)
	project := auditProject(t, db)
	kind := "test-" + uuid.NewString()
	auditEntry(t, db, &project, 100, kind, "create", nil)
	auditEntry(t, db, nil, 100, kind, "create", nil)

	logs, total, err := repo.ListByProjectID(uuid.Nil, 1, 20, "", "", nil)
	require.NoError(t, err)
	assert.Empty(t, logs)
	assert.Zero(t, total)

	exported, err := repo.ExportByProjectID(uuid.Nil, "", "", nil)
	require.NoError(t, err)
	assert.Empty(t, exported)

	deleted, err := repo.DeleteOlderThan(uuid.Nil, 1)
	require.NoError(t, err)
	assert.Zero(t, deleted)
}

// The clean-up deletes other tests' rows too, so it runs in a transaction that
// is rolled back.
func TestAuditLogRepository_DeleteSystemOlderThan(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewAuditLogRepository(db)
	project := auditProject(t, db)
	kind := "test-" + uuid.NewString()

	auditEntry(t, db, nil, 31, kind, "sign_in", nil)
	recent := auditEntry(t, db, nil, 29, kind, "sign_in", nil)
	oldInProject := auditEntry(t, db, &project, 31, kind, "create", nil)
	recentInProject := auditEntry(t, db, &project, 29, kind, "create", nil)

	count := func(where string) (n int64) {
		require.NoError(t, db.Model(&models.AuditLog{}).Where(where).Count(&n).Error)
		return n
	}
	due := count("project_id IS NULL AND created_at < NOW() - INTERVAL '30 days'")
	inProjects := count("project_id IS NOT NULL")

	deleted, err := repo.DeleteSystemOlderThan(30)

	require.NoError(t, err)
	assert.Equal(t, due, deleted)
	assert.Equal(t, inProjects, count("project_id IS NOT NULL"))
	var left []models.AuditLog
	require.NoError(t, db.Where("resource_type = ?", kind).Find(&left).Error)
	assert.ElementsMatch(t, []uuid.UUID{recent, oldInProject, recentInProject}, auditIDs(left))
}
