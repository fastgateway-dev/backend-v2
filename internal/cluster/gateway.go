package cluster

import (
	"context"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/google/uuid"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

// CreateGateway creates a Gateway resource in Kubernetes
func (s *Client) CreateGateway(ctx context.Context, projectID uuid.UUID, config *kubernetes.GatewayConfig) error {
	// Ensure namespace exists first
	if err := s.EnsureNamespace(ctx, projectID, config.Namespace); err != nil {
		return fmt.Errorf("failed to ensure namespace: %w", err)
	}

	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.networking.k8s.io",
		Version:  "v1",
		Resource: "gateways",
	}

	gateway := kubernetes.BuildGatewayObject(config)

	_, err = client.Resource(gvr).Namespace(config.Namespace).Create(ctx, gateway, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create gateway: %w", err)
	}

	return nil
}

// UpdateGateway updates a Gateway resource in Kubernetes, preserving its
// resourceVersion. It is idempotent: if the Gateway does not exist yet, it
// creates it instead of erroring.
//
// It is the only write path for a stream's Gateway (claim changes and the
// startup reconcile both go through it), so a Conflict - another writer
// bumped the resourceVersion between our Get and Update - re-reads the
// Gateway and retries (retry.DefaultRetry) instead of failing the write.
func (s *Client) UpdateGateway(ctx context.Context, projectID uuid.UUID, config *kubernetes.GatewayConfig) error {
	// Ensure namespace exists first
	if err := s.EnsureNamespace(ctx, projectID, config.Namespace); err != nil {
		return fmt.Errorf("failed to ensure namespace: %w", err)
	}

	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.networking.k8s.io",
		Version:  "v1",
		Resource: "gateways",
	}
	gateways := client.Resource(gvr).Namespace(config.Namespace)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		gateway := kubernetes.BuildGatewayObject(config)

		existing, err := gateways.Get(ctx, config.Name, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				if _, cerr := gateways.Create(ctx, gateway, metav1.CreateOptions{}); cerr != nil {
					return fmt.Errorf("failed to create gateway: %w", cerr)
				}
				return nil
			}
			return fmt.Errorf("failed to get existing gateway: %w", err)
		}

		// Preserve the resourceVersion from existing object
		gateway.SetResourceVersion(existing.GetResourceVersion())
		gateway.SetUID(existing.GetUID())

		if _, err := gateways.Update(ctx, gateway, metav1.UpdateOptions{}); err != nil {
			// %w keeps the Conflict visible to RetryOnConflict.
			return fmt.Errorf("failed to update gateway: %w", err)
		}
		return nil
	})
}

// GetGateway reads a Gateway back from the project's cluster. Read-only: the
// stream entry-point view uses it for status.addresses. The API server's
// error is returned unwrapped, so callers can test it with
// k8serrors.IsNotFound (a Gateway that is not deployed yet).
func (s *Client) GetGateway(ctx context.Context, projectID uuid.UUID, namespace, name string) (*unstructured.Unstructured, error) {
	client, err := s.getClient(projectID)
	if err != nil {
		return nil, err
	}
	return client.Resource(kubernetes.GatewayGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
}

// DeleteGateway deletes a Gateway resource from Kubernetes
func (s *Client) DeleteGateway(ctx context.Context, projectID uuid.UUID, namespace, name string) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.networking.k8s.io",
		Version:  "v1",
		Resource: "gateways",
	}

	err = client.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			// Already gone: a retried delete must not fail on it.
			return nil
		}
		return fmt.Errorf("failed to delete gateway: %w", err)
	}

	return nil
}

// CreateGatewayClass creates a GatewayClass resource in Kubernetes
func (s *Client) CreateGatewayClass(ctx context.Context, projectID uuid.UUID, config *kubernetes.GatewayClassConfig) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.networking.k8s.io",
		Version:  "v1",
		Resource: "gatewayclasses",
	}

	gatewayClass := kubernetes.BuildGatewayClassObject(config)

	_, err = client.Resource(gvr).Create(ctx, gatewayClass, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create gatewayclass: %w", err)
	}

	return nil
}

// DeleteGatewayClass deletes a GatewayClass resource from Kubernetes
func (s *Client) DeleteGatewayClass(ctx context.Context, projectID uuid.UUID, name string) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.networking.k8s.io",
		Version:  "v1",
		Resource: "gatewayclasses",
	}

	err = client.Resource(gvr).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			// Already gone: a retried delete must not fail on it.
			return nil
		}
		return fmt.Errorf("failed to delete gatewayclass: %w", err)
	}

	return nil
}

// CreateEnvoyProxy creates an EnvoyProxy resource in Kubernetes
func (s *Client) CreateEnvoyProxy(ctx context.Context, projectID uuid.UUID, config *kubernetes.EnvoyProxyConfig) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.envoyproxy.io",
		Version:  "v1alpha1",
		Resource: "envoyproxies",
	}

	envoyProxy := kubernetes.BuildEnvoyProxyObject(config)

	_, err = client.Resource(gvr).Namespace(config.Namespace).Create(ctx, envoyProxy, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create envoyproxy: %w", err)
	}

	return nil
}

// UpdateEnvoyProxy replaces an EnvoyProxy in place, or creates it when it is
// missing. It never deletes: running gateways read their settings from this
// object, so a config the API server rejects must leave the old one there.
func (s *Client) UpdateEnvoyProxy(ctx context.Context, projectID uuid.UUID, config *kubernetes.EnvoyProxyConfig) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.envoyproxy.io",
		Version:  "v1alpha1",
		Resource: "envoyproxies",
	}

	err = updateUnstructuredWithRetry(ctx, client.Resource(gvr).Namespace(config.Namespace), config.Name, kubernetes.BuildEnvoyProxyObject(config))
	if k8serrors.IsNotFound(err) {
		return s.CreateEnvoyProxy(ctx, projectID, config)
	}
	if err != nil {
		return fmt.Errorf("failed to update envoyproxy: %w", err)
	}
	return nil
}

// DeleteEnvoyProxy deletes an EnvoyProxy resource from Kubernetes
func (s *Client) DeleteEnvoyProxy(ctx context.Context, projectID uuid.UUID, namespace, name string) error {
	client, err := s.getClient(projectID)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{
		Group:    "gateway.envoyproxy.io",
		Version:  "v1alpha1",
		Resource: "envoyproxies",
	}

	err = client.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			// Already gone: a retried delete must not fail on it.
			return nil
		}
		return fmt.Errorf("failed to delete envoyproxy: %w", err)
	}

	return nil
}
