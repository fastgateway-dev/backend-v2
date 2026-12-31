//go:build e2e

package traffic

import (
	"context"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
)

// TestRateLimitPerIP ports rate_limiting/test_per_ip.py:
// test_rate_limit_per_ip. Already a real assertion in the Python source
// (assert got_429); ported unchanged in spirit, using harness.UniqueName
// instead of the fixed "reg-ratelimit-perip".
func TestRateLimitPerIP(t *testing.T) {
	t.Parallel()

	_, path, cfg := backendRouteConfig(t)
	cfg.BackendTrafficPolicy = &routeplan.BackendTrafficPolicyInput{
		RateLimit: &models.RateLimitConfig{
			Global: &models.GlobalRateLimitConfig{
				Rules: []models.RateLimitRule{{
					ClientSelectors: []models.RateLimitSelector{{
						SourceCIDR: &models.RateLimitSourceCIDR{Value: "0.0.0.0/0", Type: "Distinct"},
					}},
					Limit: models.RateLimitValue{Requests: 3, Unit: "Minute"},
				}},
			},
		},
	}

	fx := harness.NewFixture(t, env)
	fx.Route(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+time.Minute)
	defer cancel()

	probe := func(ctx context.Context) (*harness.Response, error) {
		return env.GW.HTTP(ctx, "GET", path)
	}
	if _, err := harness.WaitForRouteLive(ctx, probe, routeLiveTimeout); err != nil {
		t.Fatalf("rate limit per ip: route never became live: %v", err)
	}

	// Poll rather than fire one burst: a BackendTrafficPolicy can be
	// Accepted before the envoy-ratelimit service has loaded its rules, and
	// until then requests pass unlimited (upstream envoyproxy/gateway#9911).
	// One request a second against a 3/minute limit must hit 429 once the
	// limit is in effect; if it never is, this fails with the last status.
	is429 := func(r *harness.Response) bool { return r.StatusCode == 429 }
	if _, err := harness.WaitForResponse(ctx, probe, is429, routeLiveTimeout); err != nil {
		t.Fatalf("rate limit per ip: never got 429 after exceeding the 3/minute per-IP limit: %v", err)
	}
}
