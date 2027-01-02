package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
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
	if m.Config != nil && !json.Valid([]byte(*m.Config)) {
		return errors.New("config must be valid JSON")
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
	URL    string
	SHA256 string
}
