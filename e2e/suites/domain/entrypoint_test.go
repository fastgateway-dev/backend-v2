//go:build e2e

package domain

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// TestDomainEntrypoint_MatchesGatewayStatus checks that the entry point of
// the seeded domain (dedicated template) reports the address its Gateway
// has been assigned. Shared mode and the not-ready path are unit-tested.
func TestDomainEntrypoint_MatchesGatewayStatus(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var ep services.DomainEntrypoint
	for {
		var err error
		ep, err = env.Editor.GetDomainEntrypoint(ctx, env.ProjectID, env.DomainID)
		if err == nil && ep.Ready {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("domain entrypoint: never became ready (last: %+v, err: %v)", ep, err)
		case <-time.After(2 * time.Second):
		}
	}

	domain, err := env.Editor.GetDomainByName(ctx, env.ProjectID, env.Cfg.DomainName)
	if err != nil {
		t.Fatalf("domain entrypoint: get domain: %v", err)
	}
	if domain.ID.String() != env.DomainID {
		t.Fatalf("domain entrypoint: domain %q has ID %s, want %s", env.Cfg.DomainName, domain.ID, env.DomainID)
	}

	obj, err := env.Kube.GetUnstructured(ctx, kubernetes.GatewayGVR, domain.Namespace, domain.K8sGatewayName)
	if err != nil {
		t.Fatalf("domain entrypoint: get gateway: %v", err)
	}
	addrs, found, err := unstructured.NestedSlice(obj.Object, "status", "addresses")
	if err != nil || !found || len(addrs) == 0 {
		t.Fatalf("domain entrypoint: gateway %s/%s has no status.addresses (found=%v, err=%v)", domain.Namespace, domain.K8sGatewayName, found, err)
	}
	first, ok := addrs[0].(map[string]interface{})
	if !ok {
		t.Fatalf("domain entrypoint: gateway address is %T, want an object", addrs[0])
	}
	want, _ := first["value"].(string)

	if len(ep.Addresses) == 0 {
		t.Fatalf("domain entrypoint: ready but no addresses: %+v", ep)
	}
	got := ep.Addresses[0]
	if got.Value != want || got.Type != "ip" || got.RecordType != "A" {
		t.Fatalf("domain entrypoint: first address = %+v, want value %q, type \"ip\", recordType \"A\"", got, want)
	}
	if ep.Mode != "dedicated" {
		t.Fatalf("domain entrypoint: mode = %q, want \"dedicated\"", ep.Mode)
	}
	if ep.Hostname != domain.Hostname {
		t.Fatalf("domain entrypoint: hostname = %q, want %q", ep.Hostname, domain.Hostname)
	}
}

// TestDomainEntrypoint_UnknownDomainIs404 checks that a domain ID that does
// not exist is reported as not found.
func TestDomainEntrypoint_UnknownDomainIs404(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := env.Editor.GetDomainEntrypoint(ctx, env.ProjectID, uuid.New().String())
	var statusErr *harness.StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("domain entrypoint: unknown domain: err = %v, want status 404", err)
	}
}
