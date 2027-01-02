package services

import (
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestFillWafFailStrategy(t *testing.T) {
	routeID := uuid.New()
	stored := func(strategy string) fakeStoredWafRepo {
		return fakeStoredWafRepo{policy: &models.WafPolicy{Config: models.WafPolicyConfig{Mode: "block", FailStrategy: strategy}}}
	}
	none := fakeStoredWafRepo{err: gorm.ErrRecordNotFound}

	for name, tc := range map[string]struct {
		repo        fakeStoredWafRepo
		routeID     *uuid.UUID
		given, want string
	}{
		"new route":                       {none, nil, "", models.WafFailOpen},
		"new route, closed":               {none, nil, models.WafFailClosed, models.WafFailClosed},
		"WAF added to a route":            {none, &routeID, "", models.WafFailOpen},
		"WAF from before the field":       {stored(""), &routeID, "", ""},
		"left out keeps closed":           {stored(models.WafFailClosed), &routeID, "", models.WafFailClosed},
		"left out keeps open":             {stored(models.WafFailOpen), &routeID, "", models.WafFailOpen},
		"old WAF switched to open":        {stored(""), &routeID, models.WafFailOpen, models.WafFailOpen},
		"open WAF switched back to close": {stored(models.WafFailOpen), &routeID, models.WafFailClosed, models.WafFailClosed},
	} {
		t.Run(name, func(t *testing.T) {
			waf := &routeplan.WafPolicyInput{Mode: "block", FailStrategy: tc.given}
			require.NoError(t, fillWafFailStrategy(tc.repo, tc.routeID, waf))
			assert.Equal(t, tc.want, waf.FailStrategy)
		})
	}

	assert.NoError(t, fillWafFailStrategy(none, nil, nil))
	err := fillWafFailStrategy(none, nil, &routeplan.WafPolicyInput{FailStrategy: "FailReload"})
	require.ErrorIs(t, err, models.ErrInvalidWafFailStrategy)
	assert.EqualError(t, err, `wafPolicy.failStrategy must be "FailOpen" or "FailClosed"`)
	boom := errors.New("boom")
	assert.ErrorIs(t, fillWafFailStrategy(fakeStoredWafRepo{err: boom}, &routeID, &routeplan.WafPolicyInput{}), boom)
}

// Rolling back to a version from before the field must not leave the route
// failing open.
func TestMapWafPolicyConfigToInput_FailStrategy(t *testing.T) {
	for saved, want := range map[string]string{"": models.WafFailClosed, models.WafFailClosed: models.WafFailClosed, models.WafFailOpen: models.WafFailOpen} {
		assert.Equal(t, want, mapWafPolicyConfigToInput(&models.WafPolicyConfig{Mode: "block", FailStrategy: saved}).FailStrategy, saved)
	}
}
