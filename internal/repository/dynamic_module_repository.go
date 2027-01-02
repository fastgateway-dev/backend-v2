package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrTemplateBusy reports that another change to the gateway template took too
// long to finish.
var ErrTemplateBusy = errors.New("another change to this gateway template is still running; try again in a moment")

const (
	templateLockWait  = 30 * time.Second
	templateLockRetry = 200 * time.Millisecond

	// MaxTemplateLocks is how many templates one backend changes at a time.
	// Each keeps a database connection and needs another for its queries.
	MaxTemplateLocks = 20
)

// DynamicModuleRepository handles the dynamic module tables.
type DynamicModuleRepository struct {
	db       *gorm.DB
	lockWait time.Duration
	holders  chan struct{}
}

// NewDynamicModuleRepository creates a DynamicModuleRepository.
func NewDynamicModuleRepository(db *gorm.DB) *DynamicModuleRepository {
	return &DynamicModuleRepository{db: db, lockWait: templateLockWait, holders: make(chan struct{}, MaxTemplateLocks)}
}

// SetLockWait changes how long WithTemplateLock waits.
func (r *DynamicModuleRepository) SetLockWait(d time.Duration) { r.lockWait = d }

// WithTemplateLock implements DynamicModuleRepositoryInterface. The lock is a
// Postgres advisory lock on a connection of its own; waiting holds none.
func (r *DynamicModuleRepository) WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error {
	pool, err := r.db.DB()
	if err != nil {
		return err
	}
	deadline := time.After(r.lockWait)
	for {
		locked, err := r.tryTemplateLock(ctx, pool, templateID, fn)
		if locked || err != nil {
			return err
		}
		select {
		case <-time.After(templateLockRetry):
		case <-deadline:
			return ErrTemplateBusy
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// tryTemplateLock runs fn if the lock is free, and reports whether it was.
func (r *DynamicModuleRepository) tryTemplateLock(ctx context.Context, pool *sql.DB, templateID uuid.UUID, fn func() error) (locked bool, err error) {
	select {
	case r.holders <- struct{}{}:
		defer func() { <-r.holders }()
	default:
		return false, nil
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()

	const key = "hashtextextended('fastgateway-template:' || $1, 0)"
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock("+key+")", templateID.String()).Scan(&locked); err != nil {
		// Postgres may have granted the lock before the request was cancelled.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return false, fmt.Errorf("lock gateway template: %w", err)
	}
	if !locked {
		return false, nil
	}
	defer func() {
		// Not ctx: it may be cancelled by now, and a connection that goes back
		// to the pool with the lock would keep it.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock("+key+")", templateID.String()); err != nil {
			log.Printf("Unlock gateway template %s, closing its connection: %v", templateID, err)
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return true, fn()
}

func ownedBy(db *gorm.DB, templateID uuid.UUID, owner models.ModuleOwner) (*gorm.DB, error) {
	db = db.Where("domain_template_id = ?", templateID)
	switch {
	case owner.RouteID != nil && owner.DomainID == nil:
		return db.Where("route_id = ?", *owner.RouteID), nil
	case owner.DomainID != nil && owner.RouteID == nil:
		return db.Where("domain_id = ?", *owner.DomainID), nil
	}
	return nil, errors.New("a dynamic module belongs to either a route or a domain")
}

// AddUse implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) AddUse(use *models.DynamicModuleUse) error {
	owner, notNull := "route_id", "route_id IS NOT NULL"
	if use.RouteID == nil {
		owner, notNull = "domain_id", "domain_id IS NOT NULL"
	}
	return r.db.Clauses(clause.OnConflict{
		Columns:     []clause.Column{{Name: "domain_template_id"}, {Name: owner}, {Name: "name"}},
		TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: notNull}}},
		DoUpdates:   clause.Assignments(map[string]any{"registered": gorm.Expr("dynamic_module_uses.registered OR excluded.registered")}),
	}).Create(use).Error
}

// Unregister implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) Unregister(templateID uuid.UUID, owner models.ModuleOwner, name string) (int64, error) {
	q, err := ownedBy(r.db.Model(&models.DynamicModuleUse{}), templateID, owner)
	if err != nil {
		return 0, err
	}
	res := q.Where("name = ? AND registered", name).Update("registered", false)
	return res.RowsAffected, res.Error
}

// DeleteUses implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) DeleteUses(templateID uuid.UUID, owner models.ModuleOwner, exceptName string) (int64, error) {
	q, err := ownedBy(r.db, templateID, owner)
	if err != nil {
		return 0, err
	}
	res := q.Where("name <> ?", exceptName).Delete(&models.DynamicModuleUse{})
	return res.RowsAffected, res.Error
}

// HasUses implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) HasUses(templateID uuid.UUID, owner models.ModuleOwner) (bool, error) {
	q, err := ownedBy(r.db, templateID, owner)
	if err != nil {
		return false, err
	}
	var n int64
	err = q.Model(&models.DynamicModuleUse{}).Limit(1).Count(&n).Error
	return n > 0, err
}

// ListUsers implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) ListUsers(templateID uuid.UUID) ([]models.DynamicModuleUser, error) {
	var users []models.DynamicModuleUser
	err := r.db.Raw(`
		SELECT u.name, u.url, u.sha256, u.route_id, d.id AS domain_id,
		       COALESCE(r.name, d.name, '') AS owner_name, COALESCE(d.namespace, '') AS namespace
		FROM dynamic_module_uses u
		LEFT JOIN routes r ON r.id = u.route_id
		LEFT JOIN domains d ON d.id = COALESCE(r.domain_id, u.domain_id)
		WHERE u.domain_template_id = ?
		ORDER BY u.url, u.sha256, owner_name, u.id`, templateID).Scan(&users).Error
	return users, err
}

// ListRegistered implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) ListRegistered(templateID uuid.UUID) ([]models.RegisteredModule, error) {
	var modules []models.RegisteredModule
	err := r.db.Model(&models.DynamicModuleUse{}).
		Distinct("name", "url", "sha256").
		Where("domain_template_id = ? AND registered", templateID).
		Order("name").Find(&modules).Error
	return modules, err
}

// SetRegistered implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) SetRegistered(templateID uuid.UUID, sha256 string, registered bool) error {
	return r.db.Model(&models.DynamicModuleUse{}).
		Where("domain_template_id = ? AND sha256 = ?", templateID, sha256).
		Update("registered", registered).Error
}

// IsStopped implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) IsStopped(templateID uuid.UUID, sha256 string) (bool, error) {
	var n int64
	err := r.db.Model(&models.StoppedDynamicModule{}).
		Where("domain_template_id = ? AND sha256 = ?", templateID, sha256).Count(&n).Error
	return n > 0, err
}

// Stop implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) Stop(stopped *models.StoppedDynamicModule) error {
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(stopped).Error
}

// Allow implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) Allow(templateID uuid.UUID, sha256 string) error {
	return r.db.Where("domain_template_id = ? AND sha256 = ?", templateID, sha256).Delete(&models.StoppedDynamicModule{}).Error
}

// ListStopped implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) ListStopped(templateID uuid.UUID) ([]models.StoppedDynamicModule, error) {
	var stopped []models.StoppedDynamicModule
	err := r.db.Select("stopped_dynamic_modules.*, users.username AS stopped_by_name").
		Joins("LEFT JOIN users ON users.id = stopped_by").
		Where("domain_template_id = ?", templateID).Order("stopped_at, sha256").Find(&stopped).Error
	return stopped, err
}

// ListRoutesWithOwnExtensions implements DynamicModuleRepositoryInterface.
func (r *DynamicModuleRepository) ListRoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error) {
	routes := r.db.Model(&models.Route{}).Select("id").Where("domain_id = ?", domainID)
	var extensions []models.EnvoyExtensionPolicy
	if err := r.db.Where("route_id IN (?)", routes).Find(&extensions).Error; err != nil {
		return nil, err
	}
	var wafs []models.WafPolicy
	if err := r.db.Where("route_id IN (?)", routes).Find(&wafs).Error; err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, p := range extensions {
		if !p.Config.IsEmpty() {
			ids = append(ids, *p.RouteID)
		}
	}
	for _, p := range wafs {
		if !p.Config.IsEmpty() {
			ids = append(ids, p.RouteID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var refs []models.RouteRef
	err := r.db.Model(&models.Route{}).Select("id", "name").Where("id IN ?", ids).Order("name").Find(&refs).Error
	return refs, err
}
