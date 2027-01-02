package kubernetes

import (
	"slices"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EnvoyGatewayControllerName is the controller name for Envoy Gateway
const EnvoyGatewayControllerName = "gateway.envoyproxy.io/gatewayclass-controller"

// EnvoyGatewayNamespace is the namespace where EnvoyProxy configs are created
const EnvoyGatewayNamespace = "envoy-gateway-system"

// GatewayClassConfig represents GatewayClass configuration
type GatewayClassConfig struct {
	Name              string
	ControllerName    string
	ParametersRefName string // Reference to EnvoyProxy config
}

// EnvoyProxyConfig represents EnvoyProxy configuration
type EnvoyProxyConfig struct {
	Name                  string
	Namespace             string
	ServiceType           string // LoadBalancer or ClusterIP
	Annotations           map[string]string
	ExternalTrafficPolicy string                           // Cluster or Local (only for LoadBalancer)
	LoadBalancerClass     string                           // optional (only for LoadBalancer)
	PodAnnotations        map[string]string                // envoyDeployment.pod.annotations
	ContainerResources    *models.ContainerResourcesConfig // envoyDeployment.container.resources
	ScalingConfig         *models.ScalingConfig            // envoyDeployment.replicas or envoyHpa
	MergeGateways         bool                             // spec.mergeGateways

	// Telemetry — see spec.telemetry on EnvoyProxy CRD.
	TelemetryAccessLog *models.TelemetryAccessLogConfig
	TelemetryTracing   *models.TelemetryTracingConfig
	TelemetryMetrics   *models.TelemetryMetricsConfig

	// GatewayClassName is the name of the GatewayClass that points at this EnvoyProxy
	// via parametersRef. Used by BuildPodPlacement to auto-fill the topology-spread
	// labelSelector to match data-plane pod labels EG applies.
	GatewayClassName string

	// PodPlacement, PDBConfig, DeploymentStrategy — see spec.provider.kubernetes on EnvoyProxy CRD.
	PodPlacement       *models.PodPlacementConfig
	PDBConfig          *models.PDBConfig
	DeploymentStrategy *models.DeploymentStrategyConfig

	// DynamicModules are the files the gateways may load. A policy that uses
	// any other module is rejected by Envoy Gateway.
	DynamicModules []models.RegisteredModule `json:"DynamicModules,omitempty"`
}

// BuildGatewayClassObject builds a GatewayClass unstructured object from the given config.
func BuildGatewayClassObject(config *GatewayClassConfig) *unstructured.Unstructured {
	spec := map[string]interface{}{
		"controllerName": config.ControllerName,
	}

	// Add parametersRef if EnvoyProxy name is provided
	if config.ParametersRefName != "" {
		spec["parametersRef"] = map[string]interface{}{
			"group":     "gateway.envoyproxy.io",
			"kind":      "EnvoyProxy",
			"name":      config.ParametersRefName,
			"namespace": EnvoyGatewayNamespace,
		}
	}

	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "gateway.networking.k8s.io/v1",
			"kind":       "GatewayClass",
			"metadata": map[string]interface{}{
				"name": config.Name,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "fastgateway",
				},
			},
			"spec": spec,
		},
	}
}

// buildDynamicModules returns spec.dynamicModules, in an order that doesn't
// change between deploys.
func buildDynamicModules(modules []models.RegisteredModule) []interface{} {
	if len(modules) == 0 {
		return nil
	}
	sorted := slices.SortedFunc(slices.Values(modules), func(a, b models.RegisteredModule) int {
		return strings.Compare(a.Name, b.Name)
	})
	entries := make([]interface{}, 0, len(sorted))
	for _, m := range sorted {
		entries = append(entries, map[string]interface{}{
			"name": m.Name,
			"source": map[string]interface{}{
				"type":   "Remote",
				"remote": map[string]interface{}{"url": m.URL, "sha256": m.SHA256},
			},
			// Unloading native code from a running process isn't safe.
			"doNotClose": true,
		})
	}
	return entries
}

// readinessPatch gives Envoy more time to answer its readiness probe.
//
// Envoy can't answer while it loads a WASM filter such as the WAF. Envoy
// Gateway's own probe allows 1 second and 1 failure, so turning on a WAF takes
// the pod out of service, and with one pod every new connection to the gateway
// fails. Envoy Gateway has no field for the probe, only this patch.
func readinessPatch() map[string]interface{} {
	return map[string]interface{}{
		"type": "StrategicMerge",
		"value": map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{
			"containers": []interface{}{map[string]interface{}{
				"name": "envoy",
				"readinessProbe": map[string]interface{}{
					"timeoutSeconds":   int64(5),
					"failureThreshold": int64(3),
				},
			}},
		}}}},
	}
}

// BuildEnvoyProxyObject builds an EnvoyProxy unstructured object from the given config.
func BuildEnvoyProxyObject(config *EnvoyProxyConfig) *unstructured.Unstructured {
	// Build kubernetes provider spec
	envoyService := map[string]interface{}{
		"type": config.ServiceType,
	}

	// Add annotations if provided
	if len(config.Annotations) > 0 {
		annotations := make(map[string]interface{})
		for k, v := range config.Annotations {
			annotations[k] = v
		}
		envoyService["annotations"] = annotations
	}

	// Add externalTrafficPolicy for LoadBalancer (if specified)
	if config.ServiceType == "LoadBalancer" && config.ExternalTrafficPolicy != "" {
		envoyService["externalTrafficPolicy"] = config.ExternalTrafficPolicy
	}

	// Add loadBalancerClass for LoadBalancer (if specified)
	if config.ServiceType == "LoadBalancer" && config.LoadBalancerClass != "" {
		envoyService["loadBalancerClass"] = config.LoadBalancerClass
	}

	envoyDeployment := map[string]interface{}{
		"patch": readinessPatch(),
	}
	hasDeploymentConfig := len(config.PodAnnotations) > 0 || config.ContainerResources != nil ||
		(config.ScalingConfig != nil && config.ScalingConfig.Type == "fixed") ||
		config.PodPlacement != nil || config.DeploymentStrategy != nil

	if hasDeploymentConfig {
		podSubMap := map[string]interface{}{}
		if len(config.PodAnnotations) > 0 {
			podAnnotations := make(map[string]interface{})
			for k, v := range config.PodAnnotations {
				podAnnotations[k] = v
			}
			podSubMap["annotations"] = podAnnotations
		}
		if pp := BuildPodPlacement(config.PodPlacement, config.GatewayClassName); pp != nil {
			for k, v := range pp {
				podSubMap[k] = v
			}
		}
		if len(podSubMap) > 0 {
			envoyDeployment["pod"] = podSubMap
		}

		if config.ContainerResources != nil {
			resources := make(map[string]interface{})
			if config.ContainerResources.Requests != nil {
				requests := make(map[string]interface{})
				if config.ContainerResources.Requests.CPU != "" {
					requests["cpu"] = config.ContainerResources.Requests.CPU
				}
				if config.ContainerResources.Requests.Memory != "" {
					requests["memory"] = config.ContainerResources.Requests.Memory
				}
				if len(requests) > 0 {
					resources["requests"] = requests
				}
			}
			if config.ContainerResources.Limits != nil {
				limits := make(map[string]interface{})
				if config.ContainerResources.Limits.CPU != "" {
					limits["cpu"] = config.ContainerResources.Limits.CPU
				}
				if config.ContainerResources.Limits.Memory != "" {
					limits["memory"] = config.ContainerResources.Limits.Memory
				}
				if len(limits) > 0 {
					resources["limits"] = limits
				}
			}
			if len(resources) > 0 {
				envoyDeployment["container"] = map[string]interface{}{
					"resources": resources,
				}
			}
		}

		if config.ScalingConfig != nil && config.ScalingConfig.Type == "fixed" && config.ScalingConfig.Replicas != nil {
			envoyDeployment["replicas"] = *config.ScalingConfig.Replicas
		}

		if strat := BuildStrategy(config.DeploymentStrategy); strat != nil {
			envoyDeployment["strategy"] = strat
		}
	}

	// Build envoyHpa spec
	var envoyHpa map[string]interface{}
	if config.ScalingConfig != nil && config.ScalingConfig.Type == "hpa" {
		envoyHpa = make(map[string]interface{})
		if config.ScalingConfig.MinReplicas != nil {
			envoyHpa["minReplicas"] = *config.ScalingConfig.MinReplicas
		}
		if config.ScalingConfig.MaxReplicas != nil {
			envoyHpa["maxReplicas"] = *config.ScalingConfig.MaxReplicas
		}
	}

	// Build kubernetes provider spec
	k8sSpec := map[string]interface{}{
		"envoyService":    envoyService,
		"envoyDeployment": envoyDeployment,
	}
	if envoyHpa != nil {
		k8sSpec["envoyHpa"] = envoyHpa
	}
	if pdb := BuildPDB(config.PDBConfig); pdb != nil {
		k8sSpec["envoyPDB"] = pdb
	}

	spec := map[string]interface{}{
		"provider": map[string]interface{}{
			"type":       "Kubernetes",
			"kubernetes": k8sSpec,
		},
	}

	if config.MergeGateways {
		spec["mergeGateways"] = true
	}

	telemetry := map[string]interface{}{}
	if al := BuildAccessLog(config.TelemetryAccessLog); al != nil {
		telemetry["accessLog"] = al
	}
	if tr := BuildTracing(config.TelemetryTracing); tr != nil {
		telemetry["tracing"] = tr
	}
	if me := BuildMetrics(config.TelemetryMetrics); me != nil {
		telemetry["metrics"] = me
	}
	if len(telemetry) > 0 {
		spec["telemetry"] = telemetry
	}

	if modules := buildDynamicModules(config.DynamicModules); modules != nil {
		spec["dynamicModules"] = modules
	}

	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "gateway.envoyproxy.io/v1alpha1",
			"kind":       "EnvoyProxy",
			"metadata": map[string]interface{}{
				"name":      config.Name,
				"namespace": config.Namespace,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "fastgateway",
				},
			},
			"spec": spec,
		},
	}
}
