package repository

import (
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"gorm.io/gorm"
)

// ssoConfigID is the id of the only sso_config row, inserted by migration
// 000017.
const ssoConfigID = "00000000-0000-0000-0000-000000000002"

// SSOConfigRepository stores the sign-in settings. OIDC, the sign-in policy
// and the JWT providers are saved separately, so each save writes only its own
// columns: writing the whole row could undo another save.
type SSOConfigRepository struct {
	db *gorm.DB
}

func NewSSOConfigRepository(db *gorm.DB) *SSOConfigRepository {
	return &SSOConfigRepository{db: db}
}

func (r *SSOConfigRepository) Get() (*models.SSOConfig, error) {
	var config models.SSOConfig
	err := r.db.First(&config).Error
	if err != nil {
		return nil, err
	}
	return &config, nil
}

// UpdateOIDC saves the OIDC settings of cfg and ignores its other fields. For
// endForced, see endForcedSessions.
func (r *SSOConfigRepository) UpdateOIDC(cfg *models.SSOConfig, endForced bool) error {
	return r.save(map[string]any{
		"enabled":                 cfg.Enabled,
		"provider_name":           cfg.ProviderName,
		"issuer_url":              cfg.IssuerURL,
		"client_id":               cfg.ClientID,
		"client_secret_encrypted": cfg.ClientSecretEncrypted,
		"scopes":                  cfg.Scopes,
	}, nil, endForced)
}

// UpdatePolicy saves the sign-in policy. For endForced, see
// endForcedSessions.
func (r *SSOConfigRepository) UpdatePolicy(p models.SignInPolicy, endForced bool) error {
	return r.save(map[string]any{
		"allowed_domains": p.AllowedDomains,
		"allowed_emails":  p.AllowedEmails,
		"auto_register":   p.AutoRegister,
		"force_sso":       p.ForceSSO,
	}, nil, endForced)
}

// ListJWTProviders lists the JWT providers by position.
func (r *SSOConfigRepository) ListJWTProviders() ([]models.SignInJWTProvider, error) {
	var providers []models.SignInJWTProvider
	err := r.db.Order("position").Find(&providers).Error
	return providers, err
}

// UpdateJWT turns JWT sign-in on or off and replaces the whole provider list.
// The order of ps sets the positions; its Position fields are ignored. For
// endForced, see endForcedSessions.
func (r *SSOConfigRepository) UpdateJWT(enabled bool, ps []models.SignInJWTProvider, endForced bool) error {
	return r.save(map[string]any{"jwt_enabled": enabled}, func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&models.SignInJWTProvider{}).Error; err != nil {
			return err
		}
		if len(ps) == 0 {
			return nil
		}
		numbered := make([]models.SignInJWTProvider, len(ps))
		for i, p := range ps {
			p.Position = i + 1
			numbered[i] = p
		}
		return tx.Create(&numbered).Error
	}, endForced)
}

// save writes the given sso_config columns, runs also (if any) and ends the
// forced sessions if asked, all in one transaction. The sso_config row is
// written first, so its lock makes concurrent saves wait for each other.
func (r *SSOConfigRepository) save(columns map[string]any, also func(tx *gorm.DB) error, endForced bool) error {
	columns["updated_at"] = gorm.Expr("now()")
	return r.db.Transaction(func(tx *gorm.DB) error {
		// A map, unlike a struct, also writes false, "" and empty lists.
		res := tx.Model(&models.SSOConfig{}).Where("id = ?", ssoConfigID).Updates(columns)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if also != nil {
			if err := also(tx); err != nil {
				return err
			}
		}
		if endForced {
			return endForcedSessions(tx)
		}
		return nil
	})
}

// endForcedSessions ends every session of the users Force SSO covers, by
// raising their token_version: everyone in the stored allowed domains, or
// everyone when there are none. Owners are exempt.
func endForcedSessions(tx *gorm.DB) error {
	return tx.Exec(`
		UPDATE users SET token_version = token_version + 1, updated_at = now()
		FROM sso_config c
		WHERE c.id = ?
		  AND users.role <> ?
		  AND (COALESCE(cardinality(c.allowed_domains), 0) = 0
		       OR lower(substring(users.email FROM '[^@]*$')) IN
		          (SELECT lower(d) FROM unnest(c.allowed_domains) AS d))`,
		ssoConfigID, models.UserRoleOwner).Error
}
