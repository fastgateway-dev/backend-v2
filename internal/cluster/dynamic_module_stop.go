package cluster

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/google/uuid"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

// SetDynamicModuleStopped takes a module out of every live
// EnvoyExtensionPolicy of one gateway, or puts it back. It edits the live
// objects, because what is stored can hold a change that isn't approved yet.
// One policy that fails doesn't keep the others from being done; failed names
// those that did, as namespace/name.
func (s *Client) SetDynamicModuleStopped(ctx context.Context, projectID uuid.UUID, namespace, gatewayID, moduleName string, stopped bool) (failed []string, err error) {
	client, err := s.getClient(projectID)
	if err != nil {
		return nil, err
	}
	policies := client.Resource(getEnvoyExtensionPolicyGVR()).Namespace(namespace)
	list, err := policies.List(ctx, metav1.ListOptions{LabelSelector: "fastgateway.dev/gateway-id=" + gatewayID})
	if err != nil {
		return nil, fmt.Errorf("list envoyextensionpolicies in %s: %w", namespace, err)
	}
	var errs []error
	for i := range list.Items {
		name := list.Items[i].GetName()
		if changed, err := kubernetes.SetDynamicModuleStopped(&list.Items[i], moduleName, stopped); err == nil && !changed {
			continue
		}
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			policy, err := policies.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			changed, err := kubernetes.SetDynamicModuleStopped(policy, moduleName, stopped)
			if err != nil || !changed {
				return err
			}
			_, err = policies.Update(ctx, policy, metav1.UpdateOptions{})
			return err
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			failed = append(failed, namespace+"/"+name)
			errs = append(errs, fmt.Errorf("update envoyextensionpolicy %s/%s: %w", namespace, name, err))
		}
	}
	return failed, errors.Join(errs...)
}
