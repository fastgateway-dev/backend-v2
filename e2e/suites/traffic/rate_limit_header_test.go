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

// TestRateLimitHeaderBased ports rate_limiting/test_header_based.py:
// test_rate_limit_header_based. Already a real assertion in the Python
// source (assert got_429); ported unchanged in spirit, using
// harness.UniqueName instead of the fixed "reg-ratelimit-header".
func TestRateLimitHeaderBased(t *testing.T) {
	t.Parallel()

	_, path, cfg := backendRouteConfig(t)
	cfg.BackendTrafficPolicy = &routeplan.BackendTrafficPolicyInput{
		RateLimit: &models.RateLimitConfig{
			Global: &models.GlobalRateLimitConfig{
				Rules: []models.RateLimitRule{{
					ClientSelectors: []models.RateLimitSelector{{
						Headers: []models.RateLimitHeaderMatch{{Name: "x-user-tier", Value: "free", Type: "Exact"}},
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
		return env.GW.HTTP(ctx, "GET", path, harness.WithHeader("x-user-tier", "free"))
	}
	if _, err := harness.WaitForRouteLive(ctx, probe, routeLiveTimeout); err != nil {
		t.Fatalf("rate limit header based: route never became live: %v", err)
	}

	// Poll rather than fire one burst: a BackendTrafficPolicy can be
	// Accepted before the envoy-ratelimit service has loaded its rules, and
	// until then requests pass unlimited (upstream envoyproxy/gateway#9911).
	// One request a second against a 3/minute limit must hit 429 once the
	// limit is in effect; if it never is, this fails with the last status.
	is429 := func(r *harness.Response) bool { return r.StatusCode == 429 }
	if _, err := harness.WaitForResponse(ctx, probe, is429, routeLiveTimeout); err != nil {
		t.Fatalf("rate limit header based: never got 429 after exceeding the 3/minute limit for x-user-tier=free: %v", err)
	}
}
