//go:build e2e

package harness

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
)

// Tests for WaitForNamedPolicyAccepted -- for policies that carry no
// route-id label, such as a domain's ClientTrafficPolicy.

func namedCTPKube(status string) *Kube {
	obj := securityPolicyObject("default", "gw-ctp", "unused", []map[string]any{
		{"type": "Accepted", "status": status, "reason": "R", "message": "msg-" + status},
	})
	obj.SetAPIVersion("gateway.envoyproxy.io/v1alpha1")
	obj.SetKind("ClientTrafficPolicy")
	return newFakeKubeWith(kubernetes.ClientTrafficPolicyGVR, "ClientTrafficPolicyList", obj)
}

func TestWaitForNamedPolicyAccepted_ReturnsWhenAccepted(t *testing.T) {
	err := WaitForNamedPolicyAccepted(context.Background(), namedCTPKube("True"), kubernetes.ClientTrafficPolicyGVR, "default", "gw-ctp", 5*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWaitForNamedPolicyAccepted_TimesOutWhenNotAccepted(t *testing.T) {
	err := WaitForNamedPolicyAccepted(context.Background(), namedCTPKube("False"), kubernetes.ClientTrafficPolicyGVR, "default", "gw-ctp", time.Second)
	if err == nil || !strings.Contains(err.Error(), "msg-False") {
		t.Fatalf("want a timeout naming the condition message, got: %v", err)
	}
}
