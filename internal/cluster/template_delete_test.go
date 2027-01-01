package cluster

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
)

// A template delete is retried until both objects are gone, so an object that
// is already gone must count as deleted, and any other failure must not.
func TestDeleteTemplateObjects(t *testing.T) {
	deletes := map[string]func(*Client) error{
		"gatewayclasses": func(c *Client) error { return c.DeleteGatewayClass(context.Background(), uuid.New(), "tmpl") },
		"envoyproxies": func(c *Client) error {
			return c.DeleteEnvoyProxy(context.Background(), uuid.New(), "envoy-gateway-system", "tmpl-config")
		},
	}
	for resource, del := range deletes {
		t.Run(resource, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
			c := &Client{testClient: dyn}
			assert.NoError(t, del(c), "already gone")

			down := errors.New("connection refused")
			dyn.PrependReactor("delete", resource, func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, down })
			assert.ErrorIs(t, del(c), down)
		})
	}
}
