package repository

import (
	"errors"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// UserRepository handles user database operations
type UserRepository struct {
	db *gorm.DB
}

// NewUserRepository creates a new user repository
func NewUserRepository(db *gorm.DB) *UserRepository {
	return &UserRepository{db: db}
}

// Create creates a new user
func (r *UserRepository) Create(user *models.User) error {
	return r.db.Create(user).Error
}

// GetByID gets a user by ID
func (r *UserRepository) GetByID(id uuid.UUID) (*models.User, error) {
	var user models.User
	err := r.db.Where("id = ?", id).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// GetByUsername gets a user by username
func (r *UserRepository) GetByUsername(username string) (*models.User, error) {
	var user models.User
	err := r.db.Where("username = ?", username).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// GetByEmail gets a user by email
func (r *UserRepository) GetByEmail(email string) (*models.User, error) {
	var user models.User
	err := r.db.Where("email = ?", email).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// FindByEmailFold finds the users with an email, ignoring case. Emails are
// unique only with their case, so there can be several.
func (r *UserRepository) FindByEmailFold(email string) ([]models.User, error) {
	var users []models.User
	err := r.db.Where("lower(email) = lower(?)", email).Order("created_at, id").Find(&users).Error
	return users, err
}

// List lists users with pagination
func (r *UserRepository) List(page, limit int, role string) ([]models.User, int64, error) {
	var users []models.User
	var total int64

	query := r.db.Model(&models.User{})

	if role != "" {
		query = query.Where("role = ?", role)
	}

	err := query.Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * limit
	err = query.Offset(offset).Limit(limit).Order("created_at DESC").Find(&users).Error
	if err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

// Update updates a user
func (r *UserRepository) Update(user *models.User) error {
	// token_version only moves through BumpTokenVersion: writing it here from
	// a copy loaded before a revocation would bring revoked tokens back.
	return r.db.Omit("token_version").Save(user).Error
}

// BumpTokenVersion increments the user's token version, revoking every
// access and refresh token issued before, and returns the new version.
func (r *UserRepository) BumpTokenVersion(id uuid.UUID) (int, error) {
	var version int
	res := r.db.Raw(
		"UPDATE users SET token_version = token_version + 1, updated_at = now() WHERE id = ? RETURNING token_version",
		id,
	).Scan(&version)
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected == 0 {
		return 0, gorm.ErrRecordNotFound
	}
	return version, nil
}

// ErrUserChanged means that a user is no longer as the caller read it, or is
// inactive or gone.
var ErrUserChanged = errors.New("the user has changed")

// ChangePassword sets a user's password hash, revokes every token issued
// before, and returns the new token version. It does so only while the account
// is active and its password, token version and email are still those of user,
// and returns ErrUserChanged otherwise. One statement does it all, so a change
// that someone else makes at the same time is never overwritten.
func (r *UserRepository) ChangePassword(user *models.User, newHash string) (int, error) {
	var version int
	res := r.db.Raw(`
		UPDATE users SET password_hash = ?, token_version = token_version + 1, updated_at = now()
		WHERE id = ? AND password_hash = ? AND token_version = ? AND email = ? AND is_active
		RETURNING token_version`,
		newHash, user.ID, user.PasswordHash, user.TokenVersion, user.Email,
	).Scan(&version)
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected == 0 {
		return 0, ErrUserChanged
	}
	return version, nil
}

// Delete deletes a user
func (r *UserRepository) Delete(id uuid.UUID) error {
	return r.db.Delete(&models.User{}, "id = ?", id).Error
}

// GetByProviderSubject gets a user by SSO provider subject identifier
func (r *UserRepository) GetByProviderSubject(subject string) (*models.User, error) {
	var user models.User
	err := r.db.Where("provider_subject = ?", subject).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// Count returns the total number of users
func (r *UserRepository) Count() (int, error) {
	var count int64
	if err := r.db.Model(&models.User{}).Count(&count).Error; err != nil {
		return 0, err
	}
	return int(count), nil
}

// CountPasswordOwners counts the owners who can sign in with a password: the
// account is active, has a password and is not linked to OIDC.
func (r *UserRepository) CountPasswordOwners() (int, error) {
	var count int64
	err := r.db.Model(&models.User{}).
		Where("role = ? AND is_active AND password_hash <> '' AND auth_provider <> 'oidc'", models.UserRoleOwner).
		Count(&count).Error
	return int(count), err
}
