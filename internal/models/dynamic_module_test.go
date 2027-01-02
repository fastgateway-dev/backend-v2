package models

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validModule() *DynamicModuleExtensionConfig {
	return &DynamicModuleExtensionConfig{URL: "https://example.com/filter.so", SHA256: strings.Repeat("a", 64)}
}

func TestDynamicModule_Validate(t *testing.T) {
	str := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		change func(*DynamicModuleExtensionConfig)
		want   string
	}{
		"minimal":              {func(*DynamicModuleExtensionConfig) {}, ""},
		"http with port":       {func(m *DynamicModuleExtensionConfig) { m.URL = "http://files.internal:8080/a/filter.so?v=1" }, ""},
		"all fields":           {func(m *DynamicModuleExtensionConfig) { m.FilterName = "auth"; m.Config = str(`{"a":1}`) }, ""},
		"no url":               {func(m *DynamicModuleExtensionConfig) { m.URL = "" }, "url is required"},
		"other scheme":         {func(m *DynamicModuleExtensionConfig) { m.URL = "oci://example.com/filter" }, "url must start with http:// or https://"},
		"uppercase scheme":     {func(m *DynamicModuleExtensionConfig) { m.URL = "HTTPS://example.com/f.so" }, "url must start with http:// or https://"},
		"no host":              {func(m *DynamicModuleExtensionConfig) { m.URL = "https:///filter.so" }, "url must have a host"},
		"only a port":          {func(m *DynamicModuleExtensionConfig) { m.URL = "https://:443/filter.so" }, "url must have a host"},
		"login in url":         {func(m *DynamicModuleExtensionConfig) { m.URL = "https://user:pw@example.com/f.so" }, "url must not contain a username or password"},
		"not a url":            {func(m *DynamicModuleExtensionConfig) { m.URL = "https://example.com/%zz" }, "url is not valid"},
		"too long":             {func(m *DynamicModuleExtensionConfig) { m.URL = "https://example.com/" + strings.Repeat("a", 4077) }, "url must be at most 4096 characters"},
		"no sha256":            {func(m *DynamicModuleExtensionConfig) { m.SHA256 = "" }, "sha256 must be 64 hexadecimal characters"},
		"short sha256":         {func(m *DynamicModuleExtensionConfig) { m.SHA256 = strings.Repeat("a", 63) }, "sha256 must be 64 hexadecimal characters"},
		"long filter name":     {func(m *DynamicModuleExtensionConfig) { m.FilterName = strings.Repeat("a", 254) }, "filterName must be at most 253 characters"},
		"config is not json":   {func(m *DynamicModuleExtensionConfig) { m.Config = str("{a:1}") }, "config must be valid JSON"},
		"largest config":       {func(m *DynamicModuleExtensionConfig) { m.Config = str(`"` + strings.Repeat("<", 32<<10-2) + `"`) }, ""},
		"config too large":     {func(m *DynamicModuleExtensionConfig) { m.Config = str(`"` + strings.Repeat("a", 32<<10-1) + `"`) }, "config must be at most 32 KiB"},
		"number out of range":  {func(m *DynamicModuleExtensionConfig) { m.Config = str(`{"limit":1e999}`) }, "config must be valid JSON"},
		"config is empty text": {func(m *DynamicModuleExtensionConfig) { m.Config = str("") }, "config must be valid JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			m := validModule()
			tc.change(m)
			err := (&EnvoyExtensionPolicyConfig{DynamicModule: m}).Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "dynamic module: "+tc.want)
			assert.NotContains(t, err.Error(), "pw", "the message must not repeat a password")
		})
	}
}

func TestDynamicModule_ValidateLowercasesSHA256(t *testing.T) {
	m := validModule()
	m.SHA256 = strings.Repeat("A", 64)
	require.NoError(t, m.Validate())
	assert.Equal(t, strings.Repeat("a", 64), m.SHA256, "Envoy Gateway only accepts lowercase")
}

func TestDynamicModule_RegisteredName(t *testing.T) {
	a, b := validModule(), validModule()
	assert.Regexp(t, regexp.MustCompile(`^fg-[0-9a-f]{32}$`), a.RegisteredName())
	b.FilterName = "other"
	assert.Equal(t, a.RegisteredName(), b.RegisteredName(), "routes with the same file share one entry")
	b.URL += "?v=2"
	assert.NotEqual(t, a.RegisteredName(), b.RegisteredName())
	c := validModule()
	c.SHA256 = strings.Repeat("b", 64)
	assert.NotEqual(t, a.RegisteredName(), c.RegisteredName())
}

func TestEnvoyExtensionPolicyConfig_ModuleOnlyIsNotEmpty(t *testing.T) {
	c := &EnvoyExtensionPolicyConfig{DynamicModule: validModule()}
	assert.False(t, c.IsEmpty())
	assert.True(t, c.HasContent())
}
