//go:build e2e

package domain

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestRetryAfterToggleAccepted proves Envoy Gateway 1.10 accepts the
// ClientTrafficPolicy of a domain that turns off the Retry-After header.
func TestRetryAfterToggleAccepted(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)

	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout)
	defer cancel()

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })

	disable := true
	if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		Headers: &models.DomainHeadersConfig{DisableRetryAfterHeader: &disable},
	}); err != nil {
		t.Fatalf("retry-after toggle: update domain settings: %v", err)
	}

	domain, err := env.Admin.GetDomainByName(ctx, env.ProjectID, env.Cfg.DomainName)
	if err != nil {
		t.Fatalf("retry-after toggle: resolve domain %q: %v", env.Cfg.DomainName, err)
	}
	ctpName := domain.K8sGatewayName + "-ctp"

	if err := harness.WaitForNamedPolicyAccepted(ctx, env.Kube, kubernetes.ClientTrafficPolicyGVR, domain.Namespace, ctpName, time.Minute); err != nil {
		t.Fatal(err)
	}
	ctp, err := env.Kube.GetUnstructured(ctx, kubernetes.ClientTrafficPolicyGVR, domain.Namespace, ctpName)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedBool(ctp.Object, "spec", "headers", "disableRetryAfterHeader"); !got {
		t.Fatalf("live ClientTrafficPolicy lacks headers.disableRetryAfterHeader: %v", ctp.Object["spec"])
	}
}
