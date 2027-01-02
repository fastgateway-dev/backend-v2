package services

import (
	"context"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// fakeL4Checker records CheckRoutePort calls and returns a canned error.
type fakeL4Checker struct {
	err   error
	calls int

	streamID  uuid.UUID
	transport string
	port      int
	exclude   *uuid.UUID
}

func (f *fakeL4Checker) CheckRoutePort(streamID uuid.UUID, transport string, port int, excludeRouteID *uuid.UUID) error {
	f.calls++
	f.streamID, f.transport, f.port, f.exclude = streamID, transport, port, excludeRouteID
	return f.err
}

// l4Config builds an L4 config that passes ValidateL4RouteConfig.
func l4Config(port int) *models.RouteConfig {
	return &models.RouteConfig{ListenerPort: port, Backends: []models.RouteBackend{
		{Type: models.BackendTypeKubernetes, Service: "pg", Namespace: "db", Port: 5432},
	}}
}

func TestValidateRouteShape_L4_RunsReservedThenCollision(t *testing.T) {
	streamID, routeID := uuid.New(), uuid.New()
	fake := &fakeL4Checker{}
	w := &routeWrite{l4Ports: fake}

	err := w.validateRouteShapeAndConflicts(l4Config(5432), nil, models.RouteProtocolUDP, uuid.Nil, &streamID, &routeID)
	require.NoError(t, err)
	assert.Equal(t, 1, fake.calls)
	assert.Equal(t, streamID, fake.streamID)
	assert.Equal(t, "UDP", fake.transport)
	assert.Equal(t, 5432, fake.port)
	require.NotNil(t, fake.exclude)
	assert.Equal(t, routeID, *fake.exclude)
}

func TestValidateRouteShape_L4_ReservedPortRejectedBeforeCollisionCheck(t *testing.T) {
	streamID := uuid.New()
	for _, port := range []int{19000, 19001, 70000} {
		fake := &fakeL4Checker{}
		w := &routeWrite{l4Ports: fake}
		err := w.validateRouteShapeAndConflicts(l4Config(port), nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
		require.Error(t, err, "port %d", port)
		assert.True(t, errors.Is(err, ErrReservedPort) || errors.Is(err, ErrInvalidListenerPort), "port %d: %v", port, err)
		assert.Zero(t, fake.calls, "static rejection must not hit the DB-backed check (port %d)", port)
	}
}

func TestValidateRouteShape_L4_PropagatesCollisionAndReserved(t *testing.T) {
	streamID := uuid.New()
	for _, sentinel := range []error{ErrPortCollision, ErrReservedPort} {
		fake := &fakeL4Checker{err: sentinel}
		w := &routeWrite{l4Ports: fake}
		err := w.validateRouteShapeAndConflicts(l4Config(5432), nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
		assert.ErrorIs(t, err, sentinel)
	}
}

func TestValidateRouteShape_L4_FailsClosedWithoutCheckerOrStream(t *testing.T) {
	streamID := uuid.New()
	w := &routeWrite{}
	assert.Error(t, w.validateRouteShapeAndConflicts(l4Config(5432), nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil),
		"an unwired checker must reject, not silently skip the collision guard")

	w = &routeWrite{l4Ports: &fakeL4Checker{}}
	assert.Error(t, w.validateRouteShapeAndConflicts(l4Config(5432), nil, models.RouteProtocolTCP, uuid.Nil, nil, nil),
		"an L4 route needs a stream")
}

func TestValidateRouteConfig_L4_SkipsPathMatchRequirement(t *testing.T) {
	// Without the carve-out an empty Matches would fail with "path matching is required".
	assert.NoError(t, validateRouteConfig(l4Config(5432), models.RouteProtocolTCP))
	assert.NoError(t, validateRouteConfig(l4Config(5432), models.RouteProtocolUDP))
	// ...and the L4 validator is what runs instead.
	cfg := l4Config(5432)
	cfg.Backends = nil
	assert.ErrorIs(t, validateRouteConfig(cfg, models.RouteProtocolTCP), ErrL4MissingBackend)
	// HTTP routes still require a path.
	assert.Error(t, validateRouteConfig(l4Config(5432), models.RouteProtocolHTTP))
}

func TestValidateRouteShape_L4_ShapeAndListenerBothRun(t *testing.T) {
	streamID := uuid.New()

	// Shape violation is reported before the DB-backed collision check runs.
	fake := &fakeL4Checker{}
	w := &routeWrite{l4Ports: fake}
	cfg := l4Config(5432)
	cfg.Matches = []models.RouteMatch{{Path: &models.PathMatch{Type: "Prefix", Value: "/"}}}
	err := w.validateRouteShapeAndConflicts(cfg, nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)
	assert.Zero(t, fake.calls)

	// A valid shape still reaches the listener collision check.
	fake = &fakeL4Checker{err: ErrPortCollision}
	w = &routeWrite{l4Ports: fake}
	err = w.validateRouteShapeAndConflicts(l4Config(5432), nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
	assert.ErrorIs(t, err, ErrPortCollision)
	assert.Equal(t, 1, fake.calls)

	// Missing port is a shape error, not a collision-check call.
	fake = &fakeL4Checker{}
	w = &routeWrite{l4Ports: fake}
	err = w.validateRouteShapeAndConflicts(l4Config(0), nil, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
	assert.ErrorIs(t, err, ErrL4MissingListenerPort)
	assert.Zero(t, fake.calls)
}

func TestValidateRouteShape_L4_RejectsHTTPOnlyBackendTrafficPolicy(t *testing.T) {
	streamID := uuid.New()
	cases := map[string]*routeplan.BackendTrafficPolicyInput{
		"rate limit":        {RateLimit: &models.RateLimitConfig{}},
		"retry":             {Retry: &models.RetryConfig{}},
		"compression":       {Compression: []models.CompressionConfig{{}}},
		"fault injection":   {FaultInjection: &models.FaultInjectionConfig{}},
		"request buffer":    {RequestBuffer: &models.RequestBufferConfig{}},
		"response override": {ResponseOverride: []models.ResponseOverrideRule{{}}},
	}
	for name, btp := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeL4Checker{}
			w := &routeWrite{l4Ports: fake}
			err := w.validateRouteShapeAndConflicts(l4Config(5432), btp, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
			assert.ErrorIs(t, err, ErrL4RejectsL7Field)
			assert.Zero(t, fake.calls)
		})
	}
	// Non-HTTP-only policy fields (load balancer, circuit breaker, health check, timeout) are allowed.
	w := &routeWrite{l4Ports: &fakeL4Checker{}}
	err := w.validateRouteShapeAndConflicts(l4Config(5432), &routeplan.BackendTrafficPolicyInput{LoadBalancer: &models.LoadBalancerConfig{}}, models.RouteProtocolTCP, uuid.Nil, &streamID, nil)
	assert.NoError(t, err)
}

func TestValidateL4PolicyInputs(t *testing.T) {
	assert.NoError(t, validateL4PolicyInputs(models.RouteProtocolTCP, "", nil, nil, nil, nil))
	assert.NoError(t, validateL4PolicyInputs(models.RouteProtocolTCP, models.SecurityModeGeneral, nil, &routeplan.EnvoyExtensionPolicyInput{}, nil, nil))
	assert.ErrorIs(t, validateL4PolicyInputs(models.RouteProtocolTCP, models.SecurityModeClient, nil, nil, nil, nil), ErrL4RejectsL7Field)
	assert.ErrorIs(t, validateL4PolicyInputs(models.RouteProtocolTCP, "", &routeplan.SecurityPolicyInput{}, nil, nil, nil), ErrL4RejectsL7Field)
	assert.ErrorIs(t, validateL4PolicyInputs(models.RouteProtocolTCP, "", nil, &routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{}}, nil, nil), ErrL4RejectsL7Field)
	assert.ErrorIs(t, validateL4PolicyInputs(models.RouteProtocolTCP, "", nil, nil, &routeplan.WafPolicyInput{}, nil), ErrL4RejectsL7Field)
	assert.ErrorIs(t, validateL4PolicyInputs(models.RouteProtocolTCP, "", nil, nil, nil, &routeplan.BackendTrafficPolicyInput{Retry: &models.RetryConfig{}}), ErrL4RejectsL7Field)
}

func TestValidateRouteOwner_ExactlyOne(t *testing.T) {
	d, s := uuid.New(), uuid.New()

	assert.NoError(t, validateRouteOwner(&d, nil), "domain only (HTTP/gRPC)")
	assert.NoError(t, validateRouteOwner(nil, &s), "stream only (L4)")
	assert.ErrorIs(t, validateRouteOwner(&d, &s), ErrRouteOwnerAmbiguous, "both set")
	assert.ErrorIs(t, validateRouteOwner(nil, nil), ErrRouteOwnerAmbiguous, "neither set")
}

func TestValidate_TCP_RejectsRequestOrientedCB(t *testing.T) {
	for name, cb := range map[string]*models.CircuitBreakerConfig{
		"maxPendingRequests":  {MaxPendingRequests: l4i64(10)},
		"maxParallelRequests": {MaxParallelRequests: l4i64(10)},
		"maxParallelRetries":  {MaxParallelRetries: l4i64(3)},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{CircuitBreaker: cb}, models.RouteProtocolTCP)
			assert.ErrorIs(t, err, ErrL4RejectsL7Field)
		})
	}
}

func TestValidate_TCP_AllowsMaxConnections(t *testing.T) {
	err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		CircuitBreaker: &models.CircuitBreakerConfig{MaxConnections: l4i64(100), MaxRequestsPerConnection: l4i64(10)},
		LoadBalancer:   &models.LoadBalancerConfig{Type: models.LoadBalancerTypeRoundRobin},
		HealthCheck: &models.HealthCheckConfig{
			Passive: &models.PassiveHealthCheckConfig{},
			Active:  &models.ActiveHealthCheckConfig{Type: "TCP"},
		},
		Timeout: &models.BTPTimeoutConfig{TCP: &models.BTPTCPTimeoutConfig{ConnectTimeout: "5s"}},
	}, models.RouteProtocolTCP)
	assert.NoError(t, err)
}

func TestValidate_TCP_RejectsHTTPActiveHealthCheckAndHTTPTimeout(t *testing.T) {
	err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		HealthCheck: &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{Type: "HTTP"}},
	}, models.RouteProtocolTCP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)

	err = validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		HealthCheck: &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{Type: "GRPC"}},
	}, models.RouteProtocolTCP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)

	err = validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		Timeout: &models.BTPTimeoutConfig{HTTP: &models.BTPHTTPTimeoutConfig{RequestTimeout: "5s"}},
	}, models.RouteProtocolTCP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)
}

func TestValidate_UDP_RejectsHealthCheck(t *testing.T) {
	err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		HealthCheck: &models.HealthCheckConfig{Passive: &models.PassiveHealthCheckConfig{}},
	}, models.RouteProtocolUDP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)
}

func TestValidate_UDP_RejectsCircuitBreakerAndTimeout(t *testing.T) {
	err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		CircuitBreaker: &models.CircuitBreakerConfig{MaxConnections: l4i64(100)},
	}, models.RouteProtocolUDP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)

	err = validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		Timeout: &models.BTPTimeoutConfig{TCP: &models.BTPTCPTimeoutConfig{ConnectTimeout: "5s"}},
	}, models.RouteProtocolUDP)
	assert.ErrorIs(t, err, ErrL4RejectsL7Field)
}

func TestValidate_UDP_AllowsLoadBalancerOnly(t *testing.T) {
	err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
		LoadBalancer: &models.LoadBalancerConfig{Type: models.LoadBalancerTypeRandom},
	}, models.RouteProtocolUDP)
	assert.NoError(t, err)
}

func l4i64(v int64) *int64 { return &v }

func TestValidateOIDCIssuerStrict(t *testing.T) {
	for _, issuer := range []string{"https://idp.example.com", "https://idp.example.com/realms/a"} {
		assert.NoError(t, validateOIDCIssuerStrict(issuer), "issuer %q", issuer)
	}
	for _, issuer := range []string{
		"http://keycloak.svc:8080/realms/a",
		"https://idp.example.com?x=1",
		"https://idp.example.com#f",
		"https://user@idp.example.com",
		"idp.example.com",
	} {
		err := validateOIDCIssuerStrict(issuer)
		require.Error(t, err, "issuer %q", issuer)
		assert.Contains(t, err.Error(), "OIDC issuer must match")
	}
}

func TestValidateStrictEG110_OnlyWhenCapability(t *testing.T) {
	projectID := uuid.New()
	off := fakeGateCaps{projectID: projectID}
	on := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapEG110StrictValidation: true}}

	httpIssuer := &routeplan.SecurityPolicyInput{OIDC: &routeplan.OIDCInput{Issuer: "http://idp.example.com"}}
	bannedLua := &routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{Type: "Inline", Inline: "getfenv(1)"}}

	for _, tc := range []struct {
		name string
		sp   *routeplan.SecurityPolicyInput
		ext  *routeplan.EnvoyExtensionPolicyInput
		want string
	}{
		{name: "issuer", sp: httpIssuer, want: "OIDC issuer must match"},
		{name: "lua", ext: bannedLua, want: "getfenv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.NoError(t, (&routeWrite{capabilities: off}).validateStrictEG110(projectID, tc.sp, tc.ext))
			assert.NoError(t, (&routeWrite{}).validateStrictEG110(projectID, tc.sp, tc.ext))
			err := (&routeWrite{capabilities: on}).validateStrictEG110(projectID, tc.sp, tc.ext)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	// Only inline scripts can be inspected.
	valueRef := &routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{Type: "ValueRef", Inline: "getfenv(1)"}}
	assert.NoError(t, (&routeWrite{capabilities: on}).validateStrictEG110(projectID, nil, valueRef))
	assert.NoError(t, (&routeWrite{capabilities: on}).validateStrictEG110(projectID, &routeplan.SecurityPolicyInput{}, nil))
}

// fakeStoredBTPRepo answers GetByRouteID from a canned policy or error.
type fakeStoredBTPRepo struct {
	repository.BackendTrafficPolicyRepositoryInterface
	policy *models.BackendTrafficPolicy
	err    error
}

func (f fakeStoredBTPRepo) GetByRouteID(uuid.UUID) (*models.BackendTrafficPolicy, error) {
	return f.policy, f.err
}

func TestRouteUpdate_HealthCheckOptionsGated(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	off := fakeGateCaps{projectID: projectID}
	on := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapHealthCheckOptions: true}}

	check := func(path, protocol string) *models.HealthCheckConfig {
		hc := &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{
			Type: "HTTP", HTTP: &models.HTTPActiveHealthCheckConfig{Path: path},
		}}
		if protocol != "" {
			hc.Active.HTTP.Protocol = &protocol
		}
		return hc
	}
	input := func(hc *models.HealthCheckConfig) *routeplan.BackendTrafficPolicyInput {
		return &routeplan.BackendTrafficPolicyInput{HealthCheck: hc}
	}
	stored := fakeStoredBTPRepo{policy: &models.BackendTrafficPolicy{
		Config: models.BackendTrafficPolicyConfig{HealthCheck: check("/healthz", "HTTP1")},
	}}
	w := &routeWrite{capabilities: off, backendTrafficPolicyRepo: stored}

	// Create: there is no stored policy, so any set option is new.
	err := w.checkHealthCheckOptions(projectID, nil, input(check("/healthz", "HTTP1")))
	require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
	assert.Contains(t, err.Error(), "healthCheck.active.http.protocol")
	assert.NoError(t, w.checkHealthCheckOptions(projectID, nil, input(check("/healthz", ""))))
	assert.NoError(t, w.checkHealthCheckOptions(projectID, nil, nil))

	// Update: the stored option is kept while another field changes.
	assert.NoError(t, w.checkHealthCheckOptions(projectID, &routeID, input(check("/ready", "HTTP1"))))
	assert.ErrorIs(t, w.checkHealthCheckOptions(projectID, &routeID, input(check("/healthz", "HTTP2"))), ErrNeedsEnvoyGateway110)

	// No stored policy: the option is new.
	missing := &routeWrite{capabilities: off, backendTrafficPolicyRepo: fakeStoredBTPRepo{err: gorm.ErrRecordNotFound}}
	assert.ErrorIs(t, missing.checkHealthCheckOptions(projectID, &routeID, input(check("/healthz", "HTTP1"))), ErrNeedsEnvoyGateway110)

	// Any other load error is returned.
	boom := errors.New("boom")
	broken := &routeWrite{capabilities: off, backendTrafficPolicyRepo: fakeStoredBTPRepo{err: boom}}
	assert.ErrorIs(t, broken.checkHealthCheckOptions(projectID, &routeID, input(check("/healthz", "HTTP1"))), boom)

	// A cluster with the capability, or no resolver, accepts the option.
	assert.NoError(t, (&routeWrite{capabilities: on, backendTrafficPolicyRepo: stored}).
		checkHealthCheckOptions(projectID, &routeID, input(check("/healthz", "HTTP2"))))
	assert.NoError(t, (&routeWrite{}).checkHealthCheckOptions(projectID, nil, input(check("/healthz", "HTTP2"))))
}

func TestRouteUpdate_HealthCheckOptionsGatedPerField(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	yes, no := true, false
	str := func(v string) *string { return &v }
	http := func(reuse *bool, protocol *string) *models.HealthCheckConfig {
		return &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{
			Type: "HTTP", DisableConnectionReuse: reuse,
			HTTP: &models.HTTPActiveHealthCheckConfig{Path: "/healthz", Protocol: protocol},
		}}
	}
	grpc := func(reuse *bool, hostname *string) *models.HealthCheckConfig {
		return &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{
			Type: "GRPC", DisableConnectionReuse: reuse,
			GRPC: &models.GRPCActiveHealthCheckConfig{Hostname: hostname},
		}}
	}
	tcp := func(reuse *bool) *models.HealthCheckConfig {
		return &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{Type: "TCP", DisableConnectionReuse: reuse}}
	}
	const (
		reuseField    = "healthCheck.active.disableConnectionReuse"
		protocolField = "healthCheck.active.http.protocol"
		hostnameField = "healthCheck.active.grpc.hostname"
	)

	for _, tc := range []struct {
		name          string
		stored, input *models.HealthCheckConfig
		rejected      string // field named by the error; empty means accepted
	}{
		{name: "remove protocol, keep reuse", stored: http(&yes, str("HTTP1")), input: http(&yes, nil)},
		{name: "remove reuse, keep protocol", stored: http(&yes, str("HTTP1")), input: http(nil, str("HTTP1"))},
		{name: "switch HTTP to TCP, keep reuse", stored: http(&yes, str("HTTP1")), input: tcp(&yes)},
		{name: "remove reuse, keep hostname", stored: grpc(&yes, str("a.internal")), input: grpc(nil, str("a.internal"))},
		{name: "change reuse", stored: http(&yes, str("HTTP1")), input: http(&no, str("HTTP1")), rejected: reuseField},
		{name: "change protocol", stored: http(&yes, str("HTTP1")), input: http(&yes, str("HTTP2")), rejected: protocolField},
		{name: "change hostname", stored: grpc(&yes, str("a.internal")), input: grpc(&yes, str("b.internal")), rejected: hostnameField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &routeWrite{
				capabilities: fakeGateCaps{projectID: projectID},
				backendTrafficPolicyRepo: fakeStoredBTPRepo{policy: &models.BackendTrafficPolicy{
					Config: models.BackendTrafficPolicyConfig{HealthCheck: tc.stored},
				}},
			}
			err := w.checkHealthCheckOptions(projectID, &routeID, &routeplan.BackendTrafficPolicyInput{HealthCheck: tc.input})
			if tc.rejected == "" {
				assert.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
			assert.EqualError(t, err, tc.rejected+" requires Envoy Gateway 1.10 or later")
		})
	}
}

func TestValidate_TCP_RejectsHealthCheckDisableConnectionReuse(t *testing.T) {
	for _, disable := range []bool{true, false} {
		err := validateL4BackendTrafficPolicy(&routeplan.BackendTrafficPolicyInput{
			HealthCheck: &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{
				Type: "TCP", DisableConnectionReuse: &disable,
			}},
		}, models.RouteProtocolTCP)
		assert.ErrorIs(t, err, ErrL4RejectsL7Field)
		assert.ErrorContains(t, err, "backendTrafficPolicy.healthCheck.active.disableConnectionReuse")
	}
}

func TestHealthCheckOptionsSet(t *testing.T) {
	no := false
	hc := func(reuse *bool) *models.HealthCheckConfig {
		return &models.HealthCheckConfig{Active: &models.ActiveHealthCheckConfig{
			Type: "GRPC", DisableConnectionReuse: reuse,
			GRPC: &models.GRPCActiveHealthCheckConfig{},
		}}
	}

	assert.False(t, healthCheckOptionsSet(nil))
	assert.False(t, healthCheckOptionsSet(hc(nil)))
	assert.True(t, healthCheckOptionsSet(hc(&no)))
}

// fakeStoredSPRepo answers GetByRouteID from a canned policy or error.
type fakeStoredSPRepo struct {
	repository.SecurityPolicyRepositoryInterface
	policy *models.SecurityPolicy
	err    error
}

func (f fakeStoredSPRepo) GetByRouteID(uuid.UUID) (*models.SecurityPolicy, error) {
	return f.policy, f.err
}

func TestRouteWrite_CORSRegexGated(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	off := fakeGateCaps{projectID: projectID}
	on := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapCORSOriginRegex: true}}

	input := func(regexes ...string) *routeplan.SecurityPolicyInput {
		return &routeplan.SecurityPolicyInput{CORS: &models.CORSConfig{AllowOriginRegexes: regexes}}
	}
	stored := fakeStoredSPRepo{policy: &models.SecurityPolicy{
		Config: models.SecurityPolicyConfig{CORS: &models.CORSConfig{AllowOriginRegexes: []string{"^https://a$"}}},
	}}
	w := &routeWrite{capabilities: off, securityPolicyRepo: stored}

	// Create: there is no stored policy, so any regex is new.
	err := w.checkCORSOriginRegexes(projectID, nil, input("^https://a$"))
	require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
	assert.EqualError(t, err, "cors.allowOriginRegexes requires Envoy Gateway 1.10 or later")
	assert.NoError(t, w.checkCORSOriginRegexes(projectID, nil, input()))
	assert.NoError(t, w.checkCORSOriginRegexes(projectID, nil, &routeplan.SecurityPolicyInput{}))
	assert.NoError(t, w.checkCORSOriginRegexes(projectID, nil, nil))

	// Update: unchanged and removed pass, changed is rejected.
	assert.NoError(t, w.checkCORSOriginRegexes(projectID, &routeID, input("^https://a$")))
	assert.NoError(t, w.checkCORSOriginRegexes(projectID, &routeID, input()))
	assert.ErrorIs(t, w.checkCORSOriginRegexes(projectID, &routeID, input("^https://b$")), ErrNeedsEnvoyGateway110)
	assert.ErrorIs(t, w.checkCORSOriginRegexes(projectID, &routeID, input("^https://a$", "^https://b$")), ErrNeedsEnvoyGateway110)

	// Nothing stored: the regex is new.
	for name, repo := range map[string]fakeStoredSPRepo{
		"no policy": {err: gorm.ErrRecordNotFound},
		"no CORS":   {policy: &models.SecurityPolicy{}},
	} {
		missing := &routeWrite{capabilities: off, securityPolicyRepo: repo}
		assert.ErrorIs(t, missing.checkCORSOriginRegexes(projectID, &routeID, input("^https://a$")), ErrNeedsEnvoyGateway110, name)
	}

	// Any other load error is returned.
	boom := errors.New("boom")
	broken := &routeWrite{capabilities: off, securityPolicyRepo: fakeStoredSPRepo{err: boom}}
	assert.ErrorIs(t, broken.checkCORSOriginRegexes(projectID, &routeID, input("^https://a$")), boom)

	// A cluster with the capability, or no resolver, accepts the regex.
	assert.NoError(t, (&routeWrite{capabilities: on, securityPolicyRepo: stored}).
		checkCORSOriginRegexes(projectID, &routeID, input("^https://b$")))
	assert.NoError(t, (&routeWrite{}).checkCORSOriginRegexes(projectID, nil, input("^https://b$")))
}

func TestValidateWriteSecurityMode_CORSOriginRegexes(t *testing.T) {
	bad := &routeplan.SecurityPolicyInput{CORS: &models.CORSConfig{AllowOriginRegexes: []string{".*"}}}
	for _, mode := range []models.SecurityMode{models.SecurityModeGeneral, models.SecurityModeClient} {
		assert.ErrorContains(t, validateWriteSecurityMode(mode, bad, true), "cors.allowOriginRegexes[0]", mode)
	}
}

func TestValidateRouteConfig_ClientIPRulesOnlyL4(t *testing.T) {
	rules := &models.L4ClientIPRules{Allow: []string{"10.0.0.0/8"}}

	for name, validate := range map[string]func(*models.RouteConfig) error{
		"http": validateHTTPRouteConfig,
		"grpc": validateGRPCRouteConfig,
	} {
		t.Run(name, func(t *testing.T) {
			err := validate(&models.RouteConfig{ClientIPRules: rules})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "clientIPRules")
		})
	}
}

func TestValidateRouteConfig_EmptyClientIPRulesAllowedOnL7(t *testing.T) {
	for name, validate := range map[string]func(*models.RouteConfig) error{
		"http": validateHTTPRouteConfig,
		"grpc": validateGRPCRouteConfig,
	} {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, validate(&models.RouteConfig{ClientIPRules: &models.L4ClientIPRules{}}))
			assert.NoError(t, validate(&models.RouteConfig{ClientIPRules: &models.L4ClientIPRules{Allow: []string{}, Deny: []string{}}}))
			err := validate(&models.RouteConfig{ClientIPRules: &models.L4ClientIPRules{Deny: []string{"10.0.0.0/8"}}})
			assert.ErrorIs(t, err, errClientIPRulesNotL4)
		})
	}
}

// forbiddenCaps fails the test when the capability is looked up.
type forbiddenCaps struct{ t *testing.T }

func (f forbiddenCaps) Has(context.Context, uuid.UUID, string) bool {
	f.t.Error("capability looked up with nothing to check")
	return true
}

func TestValidateStrictEG110_NoLookupWithNothingToCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		sp  *routeplan.SecurityPolicyInput
		ext *routeplan.EnvoyExtensionPolicyInput
	}{
		"nothing":   {},
		"empty":     {sp: &routeplan.SecurityPolicyInput{}, ext: &routeplan.EnvoyExtensionPolicyInput{}},
		"value ref": {ext: &routeplan.EnvoyExtensionPolicyInput{Lua: &models.LuaExtensionConfig{Type: "ValueRef"}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := &routeWrite{capabilities: forbiddenCaps{t}}
			assert.NoError(t, w.validateStrictEG110(uuid.New(), tc.sp, tc.ext))
		})
	}
}

func TestRouteWrite_CORSRegexReorderIsNotAChange(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	stored := []string{"^https://b$", "^https://a$"}
	w := &routeWrite{capabilities: fakeGateCaps{projectID: projectID}, securityPolicyRepo: fakeStoredSPRepo{policy: &models.SecurityPolicy{
		Config: models.SecurityPolicyConfig{CORS: &models.CORSConfig{AllowOriginRegexes: stored}},
	}}}
	check := func(regexes []string) error {
		return w.checkCORSOriginRegexes(projectID, &routeID, &routeplan.SecurityPolicyInput{CORS: &models.CORSConfig{AllowOriginRegexes: regexes}})
	}

	input := []string{"^https://a$", "^https://b$"}
	assert.NoError(t, check(input))
	assert.Equal(t, []string{"^https://a$", "^https://b$"}, input, "input is not reordered")
	assert.Equal(t, []string{"^https://b$", "^https://a$"}, stored, "stored value is not reordered")
	assert.ErrorIs(t, check([]string{"^https://a$", "^https://c$"}), ErrNeedsEnvoyGateway110)
	assert.ErrorIs(t, check([]string{"^https://a$", "^https://a$"}), ErrNeedsEnvoyGateway110)
}

func TestRouteWrite_UDPClientIPRulesReorderIsNotAChange(t *testing.T) {
	projectID := uuid.New()
	w := &routeWrite{capabilities: fakeGateCaps{projectID: projectID}}
	stored := &models.L4ClientIPRules{Allow: []string{"10.0.0.2/32", "10.0.0.1/32"}, Deny: []string{"10.0.1.2/32", "10.0.1.1/32"}}
	check := func(rules *models.L4ClientIPRules) error {
		return w.checkUDPClientIPRules(projectID, models.RouteProtocolUDP, rules, stored)
	}

	input := &models.L4ClientIPRules{Allow: []string{"10.0.0.1/32", "10.0.0.2/32"}, Deny: []string{"10.0.1.1/32", "10.0.1.2/32"}}
	assert.NoError(t, check(input))
	assert.Equal(t, []string{"10.0.0.1/32", "10.0.0.2/32"}, input.Allow, "input is not reordered")
	assert.Equal(t, []string{"10.0.0.2/32", "10.0.0.1/32"}, stored.Allow, "stored value is not reordered")
	assert.Equal(t, []string{"10.0.1.2/32", "10.0.1.1/32"}, stored.Deny, "stored value is not reordered")

	assert.ErrorIs(t, check(&models.L4ClientIPRules{Allow: []string{"10.0.0.1/32", "10.0.0.3/32"}, Deny: input.Deny}), ErrNeedsEnvoyGateway110)
	// Moving entries between allow and deny is a change.
	assert.ErrorIs(t, check(&models.L4ClientIPRules{Allow: input.Deny, Deny: input.Allow}), ErrNeedsEnvoyGateway110)
}

// fakeStoredWafRepo returns one stored WAF policy or an error.
type fakeStoredWafRepo struct {
	repository.WafPolicyRepositoryInterface
	policy *models.WafPolicy
	err    error
}

func (f fakeStoredWafRepo) GetByRouteID(uuid.UUID) (*models.WafPolicy, error) {
	return f.policy, f.err
}

func (f fakeStoredWafRepo) DeleteByRouteID(uuid.UUID) error { return f.err }

func TestRouteWrite_WAFVMSharingGated(t *testing.T) {
	projectID, routeID := uuid.New(), uuid.New()
	off := fakeGateCaps{projectID: projectID}
	on := fakeGateCaps{projectID: projectID, enabled: map[string]bool{capabilities.CapWasmVMSharing: true}}
	input := func(scope string) *routeplan.WafPolicyInput {
		return &routeplan.WafPolicyInput{Mode: "block", VMSharingScope: scope}
	}
	stored := func(scope string) fakeStoredWafRepo {
		return fakeStoredWafRepo{policy: &models.WafPolicy{Config: models.WafPolicyConfig{Mode: "detect", VMSharingScope: scope}}}
	}

	// An unknown scope is refused whatever the version.
	for _, caps := range []fakeGateCaps{off, on} {
		w := &routeWrite{capabilities: caps, wafPolicyRepo: stored("")}
		err := w.checkWAFVMSharing(projectID, nil, input("Gateway"))
		require.ErrorIs(t, err, models.ErrInvalidVMSharingScope)
		assert.EqualError(t, err, `wafPolicy.vmSharingScope must be "Policy" or "Namespace"`)
	}

	// Create: only Namespace needs the newer version.
	w := &routeWrite{capabilities: off, wafPolicyRepo: stored(models.WasmVMSharingNamespace)}
	err := w.checkWAFVMSharing(projectID, nil, input(models.WasmVMSharingNamespace))
	require.ErrorIs(t, err, ErrNeedsEnvoyGateway110)
	assert.EqualError(t, err, "wafPolicy.vmSharingScope requires Envoy Gateway 1.10 or later")
	assert.NoError(t, w.checkWAFVMSharing(projectID, nil, input(models.WasmVMSharingPolicy)))
	assert.NoError(t, w.checkWAFVMSharing(projectID, nil, input("")))
	assert.NoError(t, w.checkWAFVMSharing(projectID, nil, nil))

	// Update: a stored Namespace can be kept or removed, and the rest of the
	// WAF policy changed.
	assert.NoError(t, w.checkWAFVMSharing(projectID, &routeID, input(models.WasmVMSharingNamespace)))
	assert.NoError(t, w.checkWAFVMSharing(projectID, &routeID, input("")))

	// Nothing stored, or another scope: Namespace is new.
	for name, repo := range map[string]fakeStoredWafRepo{
		"no policy":    {err: gorm.ErrRecordNotFound},
		"no scope":     stored(""),
		"policy scope": stored(models.WasmVMSharingPolicy),
	} {
		w := &routeWrite{capabilities: off, wafPolicyRepo: repo}
		assert.ErrorIs(t, w.checkWAFVMSharing(projectID, &routeID, input(models.WasmVMSharingNamespace)), ErrNeedsEnvoyGateway110, name)
	}

	// Any other load error is returned.
	boom := errors.New("boom")
	failing := &routeWrite{capabilities: off, wafPolicyRepo: fakeStoredWafRepo{err: boom}}
	assert.ErrorIs(t, failing.checkWAFVMSharing(projectID, &routeID, input(models.WasmVMSharingNamespace)), boom)

	supported := &routeWrite{capabilities: on, wafPolicyRepo: stored("")}
	assert.NoError(t, supported.checkWAFVMSharing(projectID, nil, input(models.WasmVMSharingNamespace)))
	assert.NoError(t, supported.checkWAFVMSharing(projectID, &routeID, input(models.WasmVMSharingNamespace)))
}

// Restoring a version goes through this mapping, so no field may be lost.
func TestMapWafPolicyConfigToInput_KeepsVMSharingScope(t *testing.T) {
	got := mapWafPolicyConfigToInput(&models.WafPolicyConfig{Mode: "block", VMSharingScope: models.WasmVMSharingNamespace})
	assert.Equal(t, models.WasmVMSharingNamespace, got.VMSharingScope)
}
