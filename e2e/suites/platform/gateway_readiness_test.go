//go:build e2e

package platform

import (
	"context"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestGatewayReadinessProbe checks that Envoy Gateway applies the probe patch to
// the running gateway, and keeps the rest of its own probe.
func TestGatewayReadinessProbe(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := env.Kube.Clientset.AppsV1().Deployments(kubernetes.EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "gateway.envoyproxy.io/owning-gateway-namespace=" + env.Cfg.Namespace,
	})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, dep := range list.Items {
		for _, c := range dep.Spec.Template.Spec.Containers {
			if c.Name != "envoy" {
				continue
			}
			checked++
			probe := c.ReadinessProbe
			if probe == nil || probe.HTTPGet == nil {
				t.Fatalf("%s: readiness probe = %+v, want Envoy Gateway's HTTP probe", dep.Name, probe)
			}
			if probe.TimeoutSeconds != 5 || probe.FailureThreshold != 3 || probe.PeriodSeconds != 5 {
				t.Errorf("%s: readiness timeout %ds, failures %d, period %ds, want 5s, 3, 5s", dep.Name, probe.TimeoutSeconds, probe.FailureThreshold, probe.PeriodSeconds)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("no Envoy deployment for a gateway in %s", env.Cfg.Namespace)
	}
}
