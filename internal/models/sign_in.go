package models

import "github.com/lib/pq"

// SignInJWTProvider is one issuer whose JWTs, set in a header by a proxy in
// front of FastGateway, sign people in. Position counts from 1.
type SignInJWTProvider struct {
	Position   int    `gorm:"primaryKey;autoIncrement:false"`
	Label      string `gorm:"not null"`
	Header     string `gorm:"not null"`
	Issuer     string `gorm:"not null"`
	Audience   string `gorm:"not null"`
	JWKSURL    string `gorm:"column:jwks_url;not null"`
	EmailClaim string `gorm:"not null"`
}

func (SignInJWTProvider) TableName() string {
	return "sign_in_jwt_providers"
}

// SignInPolicy decides who may sign in with OIDC or JWT. It is stored in the
// sso_config row.
type SignInPolicy struct {
	AllowedDomains, AllowedEmails pq.StringArray
	AutoRegister, ForceSSO        bool
}
