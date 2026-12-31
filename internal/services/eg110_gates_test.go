package services

import (
	"context"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGateCaps is a capability resolver backed by a set of enabled names. It
// only answers true for its own project.
type fakeGateCaps struct {
	projectID uuid.UUID
	enabled   map[string]bool
}

func (f fakeGateCaps) Has(_ context.Context, projectID uuid.UUID, name string) bool {
	return projectID == f.projectID && f.enabled[name]
}

func TestCheckGates_RejectsNewValueWithoutCapability(t *testing.T) {
	projectID := uuid.New()
	caps := fakeGateCaps{projectID: projectID}

	err := checkGates(context.Background(), caps, projectID, []gatedValue{
		{Capability: capabilities.CapCORSOriginRegex, Field: "securityPolicy.cors.allowOriginRegex", Set: true, Changed: true},
	})

	require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
	assert.EqualError(t, err, "securityPolicy.cors.allowOriginRegex requires Envoy Gateway 1.10 or later")
}

func TestCheckGates_ReportsFirstRejectedValue(t *testing.T) {
	projectID := uuid.New()
	caps := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapRetryAfterToggle: true}}

	err := checkGates(context.Background(), caps, projectID, []gatedValue{
		{Capability: capabilities.CapRetryAfterToggle, Field: "first", Set: true, Changed: true},
		{Capability: capabilities.CapHealthCheckOptions, Field: "second", Set: true, Changed: true},
		{Capability: capabilities.CapCORSOriginRegex, Field: "third", Set: true, Changed: true},
	})

	require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
	assert.Contains(t, err.Error(), "second")
}

func TestCheckGates_AllowsUnchangedValueWithoutCapability(t *testing.T) {
	projectID := uuid.New()
	err := checkGates(context.Background(), fakeGateCaps{projectID: projectID}, projectID, []gatedValue{
		{Capability: capabilities.CapCORSOriginRegex, Field: "f", Set: true, Changed: false},
	})
	assert.NoError(t, err)
}

func TestCheckGates_AllowsWithCapability(t *testing.T) {
	projectID := uuid.New()
	caps := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapCORSOriginRegex: true}}
	err := checkGates(context.Background(), caps, projectID, []gatedValue{
		{Capability: capabilities.CapCORSOriginRegex, Field: "f", Set: true, Changed: true},
	})
	assert.NoError(t, err)
}

func TestCheckGates_IgnoresUnsetValues(t *testing.T) {
	projectID := uuid.New()
	// Changed without Set is a value being cleared, which is always allowed.
	err := checkGates(context.Background(), fakeGateCaps{projectID: projectID}, projectID, []gatedValue{
		{Capability: capabilities.CapCORSOriginRegex, Field: "f", Set: false, Changed: true},
	})
	assert.NoError(t, err)
}

func TestCheckGates_NilResolverAllows(t *testing.T) {
	err := checkGates(context.Background(), nil, uuid.New(), []gatedValue{
		{Capability: capabilities.CapCORSOriginRegex, Field: "f", Set: true, Changed: true},
	})
	assert.NoError(t, err)
}

func TestDomainService_SetCapabilities_NeedsEG110Wiring(t *testing.T) {
	s := &DomainService{}
	caps := fakeGateCaps{projectID: uuid.New()}
	s.SetCapabilities(caps)
	assert.Equal(t, caps.projectID, s.capabilities.(fakeGateCaps).projectID)
}
