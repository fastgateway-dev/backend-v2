package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DynamicModuleExtensionConfig is an Envoy dynamic module: a shared library
// that Envoy downloads and runs inside its own process.
type DynamicModuleExtensionConfig struct {
	URL        string  `json:"url"`
	SHA256     string  `json:"sha256"`
	FilterName string  `json:"filterName,omitempty"` // for files with several filters
	Config     *string `json:"config,omitempty"`     // JSON, passed to the module
}

const (
	dynamicModuleMaxURL        = 4096
	dynamicModuleMaxFilterName = 253
	// Stopping a module keeps its config in an annotation. Kubernetes allows
	// 256 KiB of those, and JSON can escape one byte as six.
	dynamicModuleMaxConfig = 32 << 10
)

var sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Validate checks the module's fields and lowercases its checksum, the only
// form Envoy Gateway accepts.
func (m *DynamicModuleExtensionConfig) Validate() error {
	if m.URL == "" {
		return errors.New("url is required")
	}
	if len(m.URL) > dynamicModuleMaxURL {
		return errors.New("url must be at most 4096 characters")
	}
	if !strings.HasPrefix(m.URL, "http://") && !strings.HasPrefix(m.URL, "https://") {
		return errors.New("url must start with http:// or https://")
	}
	// The parser's error repeats the URL, which may hold a password.
	u, err := url.Parse(m.URL)
	if err != nil {
		return errors.New("url is not valid")
	}
	if u.User != nil {
		return errors.New("url must not contain a username or password: everyone who can see the route can see it")
	}
	if u.Hostname() == "" {
		return errors.New("url must have a host")
	}
	m.SHA256 = strings.ToLower(m.SHA256)
	if !sha256Pattern.MatchString(m.SHA256) {
		return errors.New("sha256 must be 64 hexadecimal characters")
	}
	if len(m.FilterName) > dynamicModuleMaxFilterName {
		return errors.New("filterName must be at most 253 characters")
	}
	if m.Config != nil {
		if len(*m.Config) > dynamicModuleMaxConfig {
			return errors.New("config must be at most 32 KiB")
		}
		// Not json.Valid: it accepts numbers that can't be decoded later.
		var config any
		if err := json.Unmarshal([]byte(*m.Config), &config); err != nil {
			return errors.New("config must be valid JSON")
		}
	}
	return nil
}

// RegisteredName is the module's name on the gateway template. It depends only
// on the file, so everything that uses one file shares one entry.
func (m *DynamicModuleExtensionConfig) RegisteredName() string {
	sum := sha256.Sum256([]byte(m.SHA256 + "\n" + m.URL))
	return "fg-" + hex.EncodeToString(sum[:])[:32]
}

// RegisteredModule is one file a gateway template lets its gateways load.
type RegisteredModule struct {
	Name   string
	URL    string `gorm:"column:url"`
	SHA256 string `gorm:"column:sha256"`
}

// ModuleOwner is the route or the domain that uses a module. Exactly one is set.
type ModuleOwner struct {
	RouteID  *uuid.UUID
	DomainID *uuid.UUID
}

// DynamicModuleUse records that a route or domain has a module deployed.
type DynamicModuleUse struct {
	ID               uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	DomainTemplateID uuid.UUID  `gorm:"type:uuid;not null"`
	RouteID          *uuid.UUID `gorm:"type:uuid"`
	DomainID         *uuid.UUID `gorm:"type:uuid"`
	Name             string     `gorm:"not null"`
	URL              string     `gorm:"column:url;not null"`
	SHA256           string     `gorm:"column:sha256;not null"`
	Registered       bool       `gorm:"not null"` // false while an admin has it stopped
	CreatedAt        time.Time  `gorm:"not null;default:now()"`
}

// TableName returns the table name for DynamicModuleUse
func (DynamicModuleUse) TableName() string { return "dynamic_module_uses" }

// StoppedDynamicModule is a file that no gateway of the template may run.
type StoppedDynamicModule struct {
	DomainTemplateID uuid.UUID  `gorm:"type:uuid;primary_key"`
	SHA256           string     `gorm:"column:sha256;primary_key"`
	StoppedBy        *uuid.UUID `gorm:"type:uuid"`
	StoppedAt        time.Time  `gorm:"not null;default:now()"`

	StoppedByName string `gorm:"->;-:migration"` // only read, and only by ListStopped
}

// DynamicModuleUser is a file and a route or domain that has it deployed.
type DynamicModuleUser struct {
	Name      string
	URL       string     `gorm:"column:url"`
	SHA256    string     `gorm:"column:sha256"`
	RouteID   *uuid.UUID // nil for a domain
	DomainID  *uuid.UUID // the route's domain, or the domain itself
	OwnerName string
	Namespace string
}

// TableName returns the table name for StoppedDynamicModule
func (StoppedDynamicModule) TableName() string { return "stopped_dynamic_modules" }

// RouteRef names a route.
type RouteRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}
