//go:build e2e

package domain

import (
	"context"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

const (
	http3MTLSOnEG17Error = "HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7"
	http3MTLSWarning     = "HTTP/3 is off for this domain while mutual TLS is on: Envoy Gateway serves it over HTTP/1.1 and HTTP/2 only, and clients still need a certificate."
)

// TestHTTP3WithMTLS turns HTTP/3 on for a domain with strict mutual TLS.
// Envoy Gateway 1.7 can't serve that, so the API refuses it; from 1.8 the
// save succeeds with a warning, and Envoy Gateway itself reports on the
// ClientTrafficPolicy that it left HTTP/3 off.
func TestHTTP3WithMTLS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+2*time.Minute)
	defer cancel()

	setupMTLSStrict(t, ctx)

	// A settings PUT replaces the whole config, so resend what is stored.
	current, err := getDomainSettings(ctx, env.ProjectID, env.DomainID)
	if err != nil {
		t.Fatalf("http3 mtls: get domain settings: %v", err)
	}
	input := services.UpdateDomainSettingsInput{
		ClientConnection:  current.ClientConnection,
		ClientIPDetection: current.ClientIPDetection,
		Timeout:           current.Timeout,
		HTTP3:             &models.HTTP3Config{Enabled: true},
		TLS:               current.TLS,
		MTLS:              current.MTLS,
		Headers:           current.Headers,
	}
	_, warnings, err := updateDomainSettingsWithWarnings(ctx, env.ProjectID, env.DomainID, input)

	if !harness.L4Supported(env.Cfg.EnvoyGatewayVersion) { // below 1.8
		requireBadRequest(t, err, http3MTLSOnEG17Error)
		return
	}
	if err != nil {
		t.Fatalf("http3 mtls: enable HTTP/3: %v", err)
	}
	if !slices.Contains(warnings, http3MTLSWarning) {
		t.Fatalf("http3 mtls: warnings = %q, want %q among them", warnings, http3MTLSWarning)
	}

	namespace, name := waitForDomainCTP(t, ctx)
	waitForCTPWarning(t, ctx, namespace, name, "UnsupportedHTTP3ClientValidation")
}

// waitForCTPWarning polls until an ancestor of the ClientTrafficPolicy reports
// a Warning condition with reason.
func waitForCTPWarning(t *testing.T, ctx context.Context, namespace, name, reason string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, routeLiveTimeout)
	defer cancel()

	var last any
	for {
		ctp, err := env.Kube.GetUnstructured(ctx, kubernetes.ClientTrafficPolicyGVR, namespace, name)
		if err != nil {
			last = err
		} else {
			last = ctp.Object["status"]
			if hasAncestorWarning(ctp, reason) {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("ClientTrafficPolicy %s/%s never reported Warning %s within %s (last: %v)", namespace, name, reason, routeLiveTimeout, last)
		case <-time.After(2 * time.Second):
		}
	}
}

func hasAncestorWarning(ctp *unstructured.Unstructured, reason string) bool {
	ancestors, _, _ := unstructured.NestedSlice(ctp.Object, "status", "ancestors")
	for _, a := range ancestors {
		ancestor, ok := a.(map[string]any)
		if !ok {
			continue
		}
		conditions, _, _ := unstructured.NestedSlice(ancestor, "conditions")
		for _, c := range conditions {
			if cond, ok := c.(map[string]any); ok && cond["type"] == "Warning" && cond["reason"] == reason {
				return true
			}
		}
	}
	return false
}
