package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// SSOConfig represents the system-level SSO configuration (singleton). Its JSON
// has only the OIDC settings; the sign-in policy and JWT sign-in have their own
// endpoints.
type SSOConfig struct {
	ID                    uuid.UUID      `gorm:"type:uuid;primary_key;default:gen_random_uuid()" json:"id"`
	Enabled               bool           `gorm:"not null;default:false" json:"enabled"`
	ProviderName          string         `gorm:"not null;default:''" json:"providerName"`
	IssuerURL             string         `gorm:"column:issuer_url;not null;default:''" json:"issuerUrl"`
	ClientID              string         `gorm:"column:client_id;not null;default:''" json:"clientId"`
	ClientSecretEncrypted string         `gorm:"column:client_secret_encrypted;not null;default:''" json:"-"`
	Scopes                pq.StringArray `gorm:"type:text[];not null;default:'{openid,email,profile}'" json:"scopes"`
	AllowedDomains        pq.StringArray `gorm:"type:text[]" json:"-"`
	AllowedEmails         pq.StringArray `gorm:"type:text[]" json:"-"`
	AutoRegister          bool           `gorm:"not null;default:true" json:"-"`
	ForceSSO              bool           `gorm:"column:force_sso;not null;default:false" json:"-"`
	JWTEnabled            bool           `gorm:"column:jwt_enabled;not null;default:false" json:"-"`
	CreatedAt             time.Time      `gorm:"not null;default:now()" json:"createdAt"`
	UpdatedAt             time.Time      `gorm:"not null;default:now()" json:"updatedAt"`
}

func (SSOConfig) TableName() string {
	return "sso_config"
}
