package repository

import (
	"errors"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrNoClientSecret means that OIDC was saved without a client secret while
// none is stored.
var ErrNoClientSecret = errors.New("no client secret is stored")

// ErrIssuerNeedsSecret means that OIDC was saved with another issuer but
// without a client secret.
var ErrIssuerNeedsSecret = errors.New("the client secret is for another issuer")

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

// UpdateOIDC saves the OIDC settings of cfg, ignores its other fields, and
// returns the whole row as saved. An empty client secret keeps the stored one,
// also when another save is changing it; with none stored, the error is
// ErrNoClientSecret. A stored secret was given for the stored issuer, so an
// empty one together with another issuer is ErrIssuerNeedsSecret. For endForced,
// see save.
func (r *SSOConfigRepository) UpdateOIDC(cfg *models.SSOConfig, endForced func(before, after *models.SSOConfig) bool) (*models.SSOConfig, error) {
	columns := map[string]any{
		"enabled":       cfg.Enabled,
		"provider_name": cfg.ProviderName,
		"issuer_url":    cfg.IssuerURL,
		"client_id":     cfg.ClientID,
		"scopes":        cfg.Scopes,
	}
	if cfg.ClientSecretEncrypted != "" {
		columns["client_secret_encrypted"] = cfg.ClientSecretEncrypted
	}
	return r.save(columns, endForced, func(_ *gorm.DB, before, after *models.SSOConfig) error {
		if after.ClientSecretEncrypted == "" {
			return ErrNoClientSecret
		}
		// Older releases kept the space around the URL.
		if cfg.ClientSecretEncrypted == "" && strings.TrimSpace(before.IssuerURL) != cfg.IssuerURL {
			return ErrIssuerNeedsSecret
		}
		return nil
	})
}

// DisableOIDC turns OIDC off and keeps its settings. For endForced, see save.
func (r *SSOConfigRepository) DisableOIDC(endForced func(before, after *models.SSOConfig) bool) error {
	_, err := r.save(map[string]any{"enabled": false}, endForced, nil)
	return err
}

// UpdatePolicy saves the sign-in policy. For endForced, see save.
func (r *SSOConfigRepository) UpdatePolicy(p models.SignInPolicy, endForced func(before, after *models.SSOConfig) bool) error {
	_, err := r.save(map[string]any{
		"allowed_domains": p.AllowedDomains,
		"allowed_emails":  p.AllowedEmails,
		"auto_register":   p.AutoRegister,
		"force_sso":       p.ForceSSO,
	}, endForced, nil)
	return err
}

// ListJWTProviders lists the JWT providers by position.
func (r *SSOConfigRepository) ListJWTProviders() ([]models.SignInJWTProvider, error) {
	var providers []models.SignInJWTProvider
	err := r.db.Order("position").Find(&providers).Error
	return providers, err
}

// UpdateJWT turns JWT sign-in on or off and replaces the whole provider list.
// The order of ps sets the positions; its Position fields are ignored. For
// endForced, see save.
func (r *SSOConfigRepository) UpdateJWT(enabled bool, ps []models.SignInJWTProvider, endForced func(before, after *models.SSOConfig) bool) error {
	_, err := r.save(map[string]any{"jwt_enabled": enabled}, endForced, func(tx *gorm.DB, _, _ *models.SSOConfig) error {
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
	})
	return err
}

// save writes the given sso_config columns, runs also (if any), and returns the
// row as saved. An error from also undoes the save. When endForced says so, it
// also ends the sessions of the users Force SSO covers. All of it is one
// transaction.
//
// Both functions get the row before and after the save. The row is locked before
// it is read, so overlapping saves wait for each other and each sees what the
// one before it saved. Deciding from an earlier read could miss that two saves
// together turn Force SSO on.
func (r *SSOConfigRepository) save(columns map[string]any, endForced func(before, after *models.SSOConfig) bool, also func(tx *gorm.DB, before, after *models.SSOConfig) error) (*models.SSOConfig, error) {
	if endForced == nil {
		panic("repository.SSOConfigRepository: a save needs a rule for ending sessions")
	}
	columns["updated_at"] = gorm.Expr("now()")
	var before, after models.SSOConfig
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&before, "id = ?", ssoConfigID).Error; err != nil {
			return err
		}
		// A map, unlike a struct, also writes false, "" and empty lists.
		if err := tx.Model(&models.SSOConfig{}).Where("id = ?", ssoConfigID).Updates(columns).Error; err != nil {
			return err
		}
		if err := tx.First(&after, "id = ?", ssoConfigID).Error; err != nil {
			return err
		}
		if also != nil {
			if err := also(tx, &before, &after); err != nil {
				return err
			}
		}
		if endForced(&before, &after) {
			return endForcedSessions(tx)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &after, nil
}

// endForcedSessions ends every session of the users Force SSO covers, by
// raising their token_version: everyone in the stored allowed domains, or
// everyone when there are none. Owners are exempt. With the collation "C",
// lower changes ASCII letters only, like the rest of the sign-in policy.
func endForcedSessions(tx *gorm.DB) error {
	return tx.Exec(`
		UPDATE users SET token_version = token_version + 1, updated_at = now()
		FROM sso_config c
		WHERE c.id = ?
		  AND users.role <> ?
		  AND (COALESCE(cardinality(c.allowed_domains), 0) = 0
		       OR lower(substring(users.email FROM '[^@]*$') COLLATE "C") IN
		          (SELECT lower(d COLLATE "C") FROM unnest(c.allowed_domains) AS d))`,
		ssoConfigID, models.UserRoleOwner).Error
}
