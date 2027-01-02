package services

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

func TestFillWafRequestBody(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	eg110 := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapWAFRequestBody: true}}
	older := fakeGateCaps{projectID: projectID}
	on, off := true, false
	stored := func(inspect *bool) fakeStoredWafRepo {
		return fakeStoredWafRepo{policy: &models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block", InspectRequestBody: inspect}}}
	}
	none := fakeStoredWafRepo{err: gorm.ErrRecordNotFound}

	for name, tc := range map[string]struct {
		caps     l4VersionResolver
		repo     fakeStoredWafRepo
		routeID  *uuid.UUID
		protocol models.RouteProtocol
		given    *bool
		want     *bool
		wantErr  error
	}{
		"new route":                                {eg110, none, nil, models.RouteProtocolHTTP, nil, &on, nil},
		"new route, turned off":                    {eg110, none, nil, models.RouteProtocolHTTP, &off, &off, nil},
		"new route, older gateway":                 {older, none, nil, models.RouteProtocolHTTP, nil, nil, nil},
		"new route, unknown cluster":               {nil, none, nil, models.RouteProtocolHTTP, nil, nil, nil},
		"new gRPC route":                           {eg110, none, nil, models.RouteProtocolGRPC, nil, nil, nil},
		"WAF added to a route":                     {eg110, none, &routeID, models.RouteProtocolHTTP, nil, &on, nil},
		"left out, saved before the field existed": {eg110, stored(nil), &routeID, models.RouteProtocolHTTP, nil, nil, nil},
		"left out keeps on":                        {eg110, stored(&on), &routeID, models.RouteProtocolHTTP, nil, &on, nil},
		"left out keeps off":                       {eg110, stored(&off), &routeID, models.RouteProtocolHTTP, nil, &off, nil},
		"existing WAF, turned on":                  {eg110, stored(nil), &routeID, models.RouteProtocolHTTP, &on, &on, nil},
		"existing WAF, turned off":                 {eg110, stored(&on), &routeID, models.RouteProtocolHTTP, &off, &off, nil},
		"turned on, older gateway":                 {older, stored(nil), &routeID, models.RouteProtocolHTTP, &on, &on, ErrNeedsEnvoyGateway110},
		"new and on, older gateway":                {older, none, nil, models.RouteProtocolHTTP, &on, &on, ErrNeedsEnvoyGateway110},
		"already on, gateway is now older":         {older, stored(&on), &routeID, models.RouteProtocolHTTP, &on, &on, nil},
		"on for gRPC":                              {eg110, none, nil, models.RouteProtocolGRPC, &on, &on, ErrWafRequestBodyHTTPOnly},
	} {
		t.Run(name, func(t *testing.T) {
			waf := &routeplan.WafPolicyInput{Mode: "block", InspectRequestBody: tc.given}
			err := fillWafRequestBody(tc.caps, tc.repo, projectID, tc.routeID, tc.protocol, waf)
			require.ErrorIs(t, err, tc.wantErr)
			if tc.wantErr != nil {
				assert.Contains(t, err.Error(), "wafPolicy.inspectRequestBody")
			}
			assert.Equal(t, tc.want, waf.InspectRequestBody)
		})
	}

	assert.NoError(t, fillWafRequestBody(eg110, none, projectID, nil, models.RouteProtocolHTTP, nil), "no WAF")
	boom := errors.New("boom")
	assert.ErrorIs(t, fillWafRequestBody(eg110, fakeStoredWafRepo{err: boom}, projectID, &routeID, models.RouteProtocolHTTP, &routeplan.WafPolicyInput{}), boom)
}

// Rolling back to a version from before the field must turn body checks off,
// and not keep what the route has now.
func TestMapWafPolicyConfigToInput_NewFields(t *testing.T) {
	on, off := true, false
	assert.Equal(t, &off, mapWafPolicyConfigToInput(&models.WafPolicyConfig{Mode: "block"}).InspectRequestBody)
	assert.Equal(t, &off, mapWafPolicyConfigToInput(&models.WafPolicyConfig{Mode: "block", InspectRequestBody: &off}).InspectRequestBody)
	input := mapWafPolicyConfigToInput(&models.WafPolicyConfig{Mode: "block", InspectRequestBody: &on, DisabledProtections: []string{"php"}})
	assert.Equal(t, &on, input.InspectRequestBody)
	assert.Equal(t, []string{"php"}, input.DisabledProtections)
}

func TestCheckWafDirectives_NewFields(t *testing.T) {
	on := true
	assert.ErrorIs(t, checkWafDirectives(&routeplan.WafPolicyInput{Mode: "block", DisabledProtections: []string{"sqli"}}), models.ErrInvalidWafProtection)

	// Fine without body checks, refused by the WAF with them.
	custom := []string{"SecRequestBodyInMemoryLimit 131072"}
	assert.NoError(t, checkWafDirectives(&routeplan.WafPolicyInput{Mode: "block", CustomDirectives: custom}))
	assert.ErrorIs(t, checkWafDirectives(&routeplan.WafPolicyInput{Mode: "block", CustomDirectives: custom, InspectRequestBody: &on}), ErrInvalidWafDirectives)
}
