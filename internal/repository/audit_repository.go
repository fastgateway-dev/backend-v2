package repository

import (
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// AuditLogRepository handles audit log database operations
type AuditLogRepository struct {
	db *gorm.DB
}

// NewAuditLogRepository creates a new audit log repository
func NewAuditLogRepository(db *gorm.DB) *AuditLogRepository {
	return &AuditLogRepository{db: db}
}

// Create creates a new audit log entry
func (r *AuditLogRepository) Create(log *models.AuditLog) error {
	return r.db.Create(log).Error
}

// auditScope selects which entries a query reads. Every query takes exactly one,
// and a project scope holds a project ID by value, so a missing ID matches
// nothing rather than every project.
type auditScope func(*gorm.DB) *gorm.DB

func inProject(projectID uuid.UUID) auditScope {
	return func(db *gorm.DB) *gorm.DB { return db.Where("project_id = ?", projectID) }
}

// withoutProject selects the system audit log: entries that never had a project,
// such as sign-ins, and those of deleted projects.
func withoutProject(db *gorm.DB) *gorm.DB { return db.Where("project_id IS NULL") }

func (r *AuditLogRepository) filtered(scope auditScope, resourceType, action string, userID *uuid.UUID) *gorm.DB {
	query := scope(r.db.Model(&models.AuditLog{}))

	if resourceType != "" {
		query = query.Where("resource_type = ?", resourceType)
	}

	if action != "" {
		query = query.Where("action = ?", action)
	}

	if userID != nil {
		query = query.Where("user_id = ?", *userID)
	}

	return query
}

func (r *AuditLogRepository) list(scope auditScope, page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error) {
	var logs []models.AuditLog
	var total int64

	query := r.filtered(scope, resourceType, action, userID)

	err := query.Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * limit
	err = query.Offset(offset).Limit(limit).Order("created_at DESC").Find(&logs).Error
	if err != nil {
		return nil, 0, err
	}

	return logs, total, nil
}

func (r *AuditLogRepository) export(scope auditScope, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error) {
	var logs []models.AuditLog

	err := r.filtered(scope, resourceType, action, userID).Order("created_at DESC").Find(&logs).Error
	if err != nil {
		return nil, err
	}

	return logs, nil
}

// ListByProjectID lists audit logs for a project with pagination and filters
func (r *AuditLogRepository) ListByProjectID(projectID uuid.UUID, page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error) {
	return r.list(inProject(projectID), page, limit, resourceType, action, userID)
}

// ListSystem lists the audit logs that have no project, with pagination and filters
func (r *AuditLogRepository) ListSystem(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error) {
	return r.list(withoutProject, page, limit, resourceType, action, userID)
}

// ExportByProjectID returns all matching audit logs for a project (no pagination)
func (r *AuditLogRepository) ExportByProjectID(projectID uuid.UUID, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error) {
	return r.export(inProject(projectID), resourceType, action, userID)
}

// ExportSystem returns all matching audit logs that have no project (no pagination)
func (r *AuditLogRepository) ExportSystem(resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error) {
	return r.export(withoutProject, resourceType, action, userID)
}

// olderThan is the SQL condition for entries past the given age.
func olderThan(days int) string {
	return fmt.Sprintf("created_at < NOW() - INTERVAL '%d days'", days)
}

// DeleteOlderThan deletes audit logs older than the specified number of days for a project
func (r *AuditLogRepository) DeleteOlderThan(projectID uuid.UUID, days int) (int64, error) {
	result := r.db.Where("project_id = ? AND "+olderThan(days), projectID).Delete(&models.AuditLog{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// DeleteSystemOlderThan deletes audit logs older than the specified number of
// days that have no project. It never deletes an entry of a project.
func (r *AuditLogRepository) DeleteSystemOlderThan(days int) (int64, error) {
	result := r.db.Where("project_id IS NULL AND " + olderThan(days)).Delete(&models.AuditLog{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}
