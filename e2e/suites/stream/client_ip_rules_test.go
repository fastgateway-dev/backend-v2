//go:build e2e

package stream

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// clientIPRuleWindow bounds how long a dial may take to reach the outcome the
// route's client IP rules call for: Envoy Gateway applies the SecurityPolicy
// asynchronously.
const clientIPRuleWindow = 30 * time.Second

// clientIPDialTimeout bounds one dial, short enough that a rejected dial is
// reported well within clientIPRuleWindow.
const clientIPDialTimeout = 3 * time.Second

// dialFunc is harness.DialTCP or harness.DialUDP.
type dialFunc func(ctx context.Context, addr string, payload []byte, timeout time.Duration) ([]byte, error)

// TestStreamTCPClientIPRules proves a tcp route's client IP deny and allow
// lists reject and admit real connections.
func TestStreamTCPClientIPRules(t *testing.T) {
	runClientIPRules(t, models.RouteProtocolTCP, "l4-echo-a", 9100, 15110, harness.DialTCP)
}

// TestStreamUDPClientIPRules is the udp counterpart; client IP rules on a
// UDPRoute need Envoy Gateway 1.10.
func TestStreamUDPClientIPRules(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	runClientIPRules(t, models.RouteProtocolUDP, "l4-echo-udp", 9101, 15111, harness.DialUDP)
}

// runClientIPRules creates one route without rules, then drives it through the
// deny and allow cases, updating, approving and deploying it for each.
func runClientIPRules(t *testing.T, protocol models.RouteProtocol, service string, backendPort, listenerPort int, dial dialFunc) {
	t.Helper()
	s := newStream(t, models.StreamPort{Transport: map[models.RouteProtocol]string{
		models.RouteProtocolTCP: "TCP",
		models.RouteProtocolUDP: "UDP",
	}[protocol], Port: listenerPort})

	input := services.CreateRouteInput{
		Name:     harness.UniqueName(t),
		Protocol: protocol,
		TeamID:   teamID(t),
		Config: models.RouteConfig{
			ListenerPort: listenerPort,
			Backends: []models.RouteBackend{
				{Type: models.BackendTypeKubernetes, Namespace: "default", Service: service, Port: backendPort, Weight: 100},
			},
		},
	}
	routeID := harness.NewStreamFixture(t, env).Route(s, input)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ip, err := env.StreamGatewayAddr(ctx, s, 2*time.Minute)
	if err != nil {
		t.Fatalf("resolve stream gateway LB: %v", err)
	}
	addr := fmt.Sprintf("%s:%d", ip, listenerPort)
	echo := func(ctx context.Context) error {
		want := []byte("hello-client-ip-rules")
		got, err := dial(ctx, addr, want, clientIPDialTimeout)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("echo: got %q want %q", got, want)
		}
		return nil
	}

	// Without rules the route must work, or a rejected dial below would prove
	// nothing (the LB port may simply not be plumbed yet).
	eventuallyDial(t, echo, true)

	cases := []struct {
		name  string
		rules models.L4ClientIPRules
		ok    bool
		// openFirst removes the previous case's rules and waits for traffic to
		// flow again, so this case's rejection is caused by its own rules.
		openFirst bool
	}{
		{name: "deny all", rules: models.L4ClientIPRules{Deny: []string{"0.0.0.0/0"}}},
		{name: "allow another network", rules: models.L4ClientIPRules{Allow: []string{"192.0.2.0/24"}}, openFirst: true},
		{name: "allow all", rules: models.L4ClientIPRules{Allow: []string{"0.0.0.0/0"}}, ok: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := harness.NewStreamFixture(t, env)
			cfg := input
			if c.openFirst {
				fx.Update(s, routeID, cfg)
				eventuallyDial(t, echo, true)
			}
			rules := c.rules
			cfg.Config.ClientIPRules = &rules
			fx.Update(s, routeID, cfg)
			eventuallyDial(t, echo, c.ok)
		})
	}
}

// eventuallyDial retries echo until it succeeds (wantOK) or fails (!wantOK),
// failing the test if that does not happen within clientIPRuleWindow.
func eventuallyDial(t *testing.T, echo func(context.Context) error, wantOK bool) {
	t.Helper()
	// The context outlives the window so that its expiry is never mistaken for
	// a rejected dial.
	ctx, cancel := context.WithTimeout(context.Background(), clientIPRuleWindow+time.Minute)
	defer cancel()

	deadline := time.Now().Add(clientIPRuleWindow)
	for {
		err := echo(ctx)
		if ctx.Err() != nil {
			t.Fatalf("dial: %v", ctx.Err())
		}
		if (err == nil) == wantOK {
			return
		}
		if time.Now().After(deadline) {
			if wantOK {
				t.Fatalf("dial never succeeded within %s: %v", clientIPRuleWindow, err)
			}
			t.Fatalf("dial still succeeds after %s; the client IP rules are not enforced", clientIPRuleWindow)
		}
		time.Sleep(time.Second)
	}
}
