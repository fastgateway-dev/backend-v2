package services

import (
	"context"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type egVersion string

func (v egVersion) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return capabilities.Evaluate(capabilities.Versions{EnvoyGateway: string(v)})[name]
}

func TestWAFImageFollowsEnvoyGatewayVersion(t *testing.T) {
	const tinyGo, goBuild = "ghcr.io/corazawaf/coraza-proxy-wasm:0.6.0", "ghcr.io/zufardhiyaulhaq/coraza-proxy-wasm:1.2.0"
	for version, want := range map[string]string{
		"1.7.5": tinyGo, "1.8.4": tinyGo, "v1.9.1": goBuild, "1.10.1": goBuild,
		"": tinyGo, // not detected: the one that loads everywhere
	} {
		assert.Equal(t, want, wafConfigFor(egVersion(version), uuid.New(), routeplan.WAFConfig{}).ImageURL(), "Envoy Gateway %q", version)
	}

	// An operator's image wins on every version; a mirror that sets only the
	// image keeps the tag it had before.
	assert.Equal(t, "mirror/waf:9", wafConfigFor(egVersion("1.10.1"), uuid.New(), routeplan.WAFConfig{Image: "mirror/waf", Tag: "9"}).ImageURL())
	assert.Equal(t, "mirror/waf:0.6.0", wafConfigFor(egVersion("1.10.1"), uuid.New(), routeplan.WAFConfig{Image: "mirror/waf"}).ImageURL())
}
