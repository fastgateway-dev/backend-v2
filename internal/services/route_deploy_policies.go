package services

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// securityPolicyPhase splits a route's SecurityPolicy deploy around the
// route itself. A route serves traffic as soon as it exists, so a policy it
// should have is applied BEFORE the route is created or updated (Envoy
// Gateway attaches it once the target appears), and a policy it should no
// longer have is deleted only AFTER the route is updated. Either way the
// route is never live with less protection than its stored config asks for.
type securityPolicyPhase int

const (
	// securityPolicyApply creates or updates the policy when the route has
	// one, and does nothing when it has none.
	securityPolicyApply securityPolicyPhase = iota
	// securityPolicyRemove deletes the policy when the route has none, and
	// does nothing when it has one.
	securityPolicyRemove
)

// deploySecurityPolicy deploys SecurityPolicy to Kubernetes if configured
// This merges CORS config from the DB security policy with authorization
// computed from: (1) direct IP allowlist in security policy, and (2) client attachments
//
// phase picks which half of the work runs; see securityPolicyPhase.
func (d *routeDeploy) deploySecurityPolicy(ctx context.Context, route *models.Route, domain *models.Domain, phase securityPolicyPhase) error {
	// Get SecurityPolicy from database
	var policy *models.SecurityPolicy
	p, err := d.securityPolicyRepo.GetByRouteID(route.ID)
	switch {
	case err == nil:
		policy = p
	case errors.Is(err, gorm.ErrRecordNotFound):
		// No SecurityPolicy configured for this route. Legitimate: policy
		// stays nil and the caller's cleanup branch removes any stale
		// cluster object.
	default:
		// Any other error is a LOOKUP FAILURE, not an absence. Returning nil
		// policy here would send a general-mode route down
		// deployGeneralSecurityPolicy's config == nil branch, which DELETES
		// the live SecurityPolicy -- stripping OIDC/JWT/API-key/IP
		// authorization from a route that is still serving -- and then
		// report success.
		return fmt.Errorf("load security policy for route %s: %w", route.ID, err)
	}

	// General mode: build SecurityPolicy directly from stored config
	if route.SecurityMode == models.SecurityModeGeneral {
		return d.deployGeneralSecurityPolicy(ctx, route, domain, policy, phase)
	}

	// Client mode: existing logic below
	// Build authorization config from IP-only client attachments
	// (clients with IP allowlisting but NOT API key/JWT - those go to per-client routes)
	authConfig, err := d.assembler.buildClientIPAuthorizationConfig(route.ID)
	if err != nil {
		return fmt.Errorf("build client IP authorization config for route %s: %w", route.ID, err)
	}

	// Check if there are any client attachments
	clientCount, err := d.assembler.countClientAttachments(route.ID)
	if err != nil {
		return fmt.Errorf("count client attachments for route %s: %w", route.ID, err)
	}

	// When clients are attached, apply DefaultTrafficPolicy to control non-client traffic
	if clientCount > 0 {
		// Check if there are API key/JWT clients (per-client routes handle their own auth)
		hasPerClientAuth := d.assembler.hasAPIKeyClientAttachments(route.ID) || d.assembler.hasJWTClientAttachments(route.ID) || d.assembler.hasMTLSClientAttachments(route.ID)

		switch route.Config.DefaultTrafficPolicy {
		case models.DefaultTrafficPolicyDeny:
			// Deny all non-client traffic, but preserve IP-only client allow rules
			// authConfig from buildClientIPAuthorizationConfig already has DefaultAction: "Deny"
			// with allow rules for IP-only clients. Only create deny-all if no IP-only clients.
			if authConfig == nil {
				authConfig = &kubernetes.AuthorizationPolicyConfig{
					DefaultAction: "Deny",
					Rules:         []kubernetes.AuthorizationRulePolicyConfig{},
				}
			}
			// Ensure default action is Deny (authConfig from IP-only clients already has this)
			authConfig.DefaultAction = "Deny"
		case models.DefaultTrafficPolicyRequireIPAllowlist:
			// Require requests to come from allowed IPs (defaultAllowedCIDRs)
			// Merge with IP-only client CIDRs so registered IP-only clients are also allowed
			var mergedRules []kubernetes.AuthorizationRulePolicyConfig

			// Add defaultAllowedCIDRs
			if len(route.Config.DefaultAllowedCIDRs) > 0 {
				cidrs := make([]string, 0, len(route.Config.DefaultAllowedCIDRs))
				for _, cidr := range route.Config.DefaultAllowedCIDRs {
					cidrs = append(cidrs, routeplan.NormalizeCIDR(cidr))
				}
				mergedRules = append(mergedRules, kubernetes.AuthorizationRulePolicyConfig{
					Action:      "Allow",
					ClientCIDRs: cidrs,
				})
			}

			// Merge IP-only client rules
			if authConfig != nil {
				mergedRules = append(mergedRules, authConfig.Rules...)
			}

			authConfig = &kubernetes.AuthorizationPolicyConfig{
				DefaultAction: "Deny",
				Rules:         mergedRules,
			}
		case models.DefaultTrafficPolicyAllowAll, "":
			// Allow all requests without client header (default behavior)
			// Keep merged auth if it exists (direct IPs + IP-only client IPs)
			// But if there are API key/JWT clients and no merged auth, create deny-all
			// to prevent unauthenticated access through the base HTTPRoute
			if hasPerClientAuth && authConfig == nil {
				authConfig = &kubernetes.AuthorizationPolicyConfig{
					DefaultAction: "Deny",
					Rules:         []kubernetes.AuthorizationRulePolicyConfig{},
				}
			}
		}
	}

	// Build base SecurityPolicy config
	config := routeplan.SecurityPolicyConfigForDeploy(route, domain, policy, authConfig)

	// Check if there's actually anything to deploy
	if config.CORS == nil && config.Authorization == nil {
		// No security features to deploy; delete existing SecurityPolicy if any
		if phase != securityPolicyRemove {
			return nil
		}
		return d.k8sPolicies.DeleteSecurityPolicy(ctx, domain.ProjectID, domain.Namespace, config.Name)
	}

	// Create or update SecurityPolicy in Kubernetes
	if phase != securityPolicyApply {
		return nil
	}
	return d.k8sPolicies.UpdateSecurityPolicy(ctx, domain.ProjectID, config)
}

// deployGeneralSecurityPolicy deploys SecurityPolicy for general mode routes
// In general mode, all security features (CORS, IP, API key, JWT, OIDC, ExtAuth) come from the DB policy
func (d *routeDeploy) deployGeneralSecurityPolicy(ctx context.Context, route *models.Route, domain *models.Domain, policy *models.SecurityPolicy, phase securityPolicyPhase) error {
	config := routeplan.SecurityPolicyConfigFromDB(route, domain, policy)
	if config == nil {
		if phase != securityPolicyRemove {
			return nil
		}
		policyName := kubernetes.SecurityPolicyName(route.K8sRouteName)
		// Also clean up ext-auth backend if it exists (legacy cleanup)
		extAuthBackendName := kubernetes.GenerateExtAuthBackendName(route.ID.String(), "")
		_ = d.k8sBackends.DeleteBackend(ctx, domain.ProjectID, domain.Namespace, extAuthBackendName)
		return d.k8sPolicies.DeleteSecurityPolicy(ctx, domain.ProjectID, domain.Namespace, policyName)
	}

	if phase != securityPolicyApply {
		return nil
	}

	// Note: ExtAuth uses direct K8s Service reference in SecurityPolicy, no Backend CRD needed
	// Clean up any legacy ext-auth Backend CRD that might exist
	if config.ExtAuth != nil {
		extAuthBackendName := kubernetes.GenerateExtAuthBackendName(route.ID.String(), "")
		_ = d.k8sBackends.DeleteBackend(ctx, domain.ProjectID, domain.Namespace, extAuthBackendName)
	}

	return d.k8sPolicies.UpdateSecurityPolicy(ctx, domain.ProjectID, config)
}

// deleteSecurityPolicy deletes SecurityPolicy from Kubernetes
func (d *routeDeploy) deleteSecurityPolicy(ctx context.Context, route *models.Route, domain *models.Domain) error {
	// Build the security policy name
	securityPolicyName := kubernetes.SecurityPolicyName(route.K8sRouteName)

	// Always delete from Kubernetes (client-mode routes create k8s SecurityPolicies
	// without a DB security_policies record, so we can't gate on DB lookup)
	if err := d.k8sPolicies.DeleteSecurityPolicy(ctx, domain.ProjectID, domain.Namespace, securityPolicyName); err != nil {
		log.Printf("Failed to delete SecurityPolicy %s from Kubernetes: %v", securityPolicyName, err)
		return err
	}

	// Delete from database if a record exists
	policy, err := d.securityPolicyRepo.GetByRouteID(route.ID)
	if err == nil {
		return d.securityPolicyRepo.Delete(policy.ID)
	}

	return nil
}

// deployClientsAndPolicies deploys everything of a live route that can carry its
// dynamic module, with the module on the gateway template's list. verb is
// "create" or "update", for errors.
func (d *routeDeploy) deployClientsAndPolicies(ctx context.Context, route *models.Route, domain *models.Domain, verb string) error {
	extPolicy, err := d.extensionPolicy(route.ID)
	if err != nil {
		return err
	}
	return d.modules.Deploy(ctx, domain.DomainTemplateID, models.ModuleOwner{RouteID: &route.ID}, dynamicModuleOf(extPolicy), func(moduleStopped bool) error {
		var staleErr error
		// Per-client routes exist only in client mode
		if route.SecurityMode == models.SecurityModeClient {
			if err := d.deployAPIKeyClients(ctx, route, domain, extPolicy, moduleStopped); err != nil {
				log.Printf("Failed to deploy API key HTTPRoutes: %v", err)
				return fmt.Errorf("failed to deploy API key HTTPRoutes: %w", err)
			}

			// Clean up stale API key routes (detached clients or clients that changed from API key to IP-only)
			if staleErr = d.cleanupStaleAPIKeyRoutes(ctx, route, domain); staleErr != nil {
				log.Printf("Failed to clean up stale API key routes: %v", staleErr)
				// Non-fatal: stale routes won't break new routing but may allow old API keys
			}
		}
		if err := d.deployTrafficAndExtensionPolicies(ctx, route, domain, extPolicy, moduleStopped, verb); err != nil {
			return err
		}
		if staleErr != nil {
			return fmt.Errorf("%w: %w", ErrModuleStillUsed, staleErr)
		}
		return nil
	})
}

// extensionPolicy returns the route's stored EnvoyExtensionPolicy, or nil for
// none. A failed lookup is an error and not "none": none deletes the live
// policy, which strips the route's extensions while it is still serving.
func (d *routeDeploy) extensionPolicy(routeID uuid.UUID) (*models.EnvoyExtensionPolicy, error) {
	policy, err := d.envoyExtensionPolicyRepo.GetByRouteID(routeID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load envoy extension policy for route %s: %w", routeID, err)
	}
	return policy, nil
}

// deployTrafficAndExtensionPolicies applies or removes the route's
// BackendTrafficPolicy and EnvoyExtensionPolicy. verb is "create" or "update",
// for errors.
//
// The order matters when the WAF reads request bodies: the bigger request buffer
// must be there first and go last. In between, Envoy would answer uploads with
// a 413.
func (d *routeDeploy) deployTrafficAndExtensionPolicies(ctx context.Context, route *models.Route, domain *models.Domain, extPolicy *models.EnvoyExtensionPolicy, moduleStopped bool, verb string) error {
	btpConfig, needsBuffer, err := d.routeTrafficPolicy(route, domain)
	if err != nil {
		return err
	}
	traffic := func() error {
		if err := d.deployBackendTrafficPolicy(ctx, route, domain, btpConfig); err != nil {
			log.Printf("Failed to %s BackendTrafficPolicy in Kubernetes: %v", verb, err)
			return fmt.Errorf("failed to %s BackendTrafficPolicy in Kubernetes: %w", verb, err)
		}
		return nil
	}
	extension := func() error {
		if err := d.deployEnvoyExtensionPolicy(ctx, route, domain, extPolicy, moduleStopped); err != nil {
			log.Printf("Failed to %s EnvoyExtensionPolicy in Kubernetes: %v", verb, err)
			return fmt.Errorf("failed to %s EnvoyExtensionPolicy in Kubernetes: %w", verb, err)
		}
		return nil
	}

	first, second := extension, traffic
	if needsBuffer {
		first, second = traffic, extension
	}
	if err := first(); err != nil {
		return err
	}
	return second()
}

// routeTrafficPolicy returns the BackendTrafficPolicy an HTTP or gRPC route
// must have, or nil for none, and whether its WAF reads request bodies. A failed
// lookup is an error and not "none": none deletes the live policy.
func (d *routeDeploy) routeTrafficPolicy(route *models.Route, domain *models.Domain) (*kubernetes.BackendTrafficPolicyConfig, bool, error) {
	policy, err := d.backendTrafficPolicyRepo.GetByRouteID(route.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, fmt.Errorf("load backend traffic policy for route %s: %w", route.ID, err)
	}
	wafPolicy, err := d.wafPolicyRepo.GetByRouteID(route.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, fmt.Errorf("load waf policy for route %s: %w", route.ID, err)
	}
	waf := wafConfigOf(wafPolicy)
	domainBTP, err := domainBufferSettings(d.backendTrafficPolicyRepo, domain.ID, waf)
	if err != nil {
		return nil, false, err
	}
	return routeplan.BuildRouteTrafficPolicyConfig(route, domain, policy, waf, domainBTP), waf.InspectsRequestBody(), nil
}

// deployBackendTrafficPolicy applies config, or removes the policy from the
// cluster when config is nil.
func (d *routeDeploy) deployBackendTrafficPolicy(ctx context.Context, route *models.Route, domain *models.Domain, config *kubernetes.BackendTrafficPolicyConfig) error {
	if config == nil {
		return d.k8sPolicies.DeleteBackendTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, kubernetes.BackendTrafficPolicyName(route.K8sRouteName))
	}
	return d.k8sPolicies.UpdateBackendTrafficPolicy(ctx, domain.ProjectID, config)
}

// deleteBackendTrafficPolicy deletes BackendTrafficPolicy from Kubernetes. It
// does not look for a database row first: the policy that only holds the WAF's
// request buffer has none.
func (d *routeDeploy) deleteBackendTrafficPolicy(ctx context.Context, route *models.Route, domain *models.Domain) error {
	if err := d.k8sPolicies.DeleteBackendTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, kubernetes.BackendTrafficPolicyName(route.K8sRouteName)); err != nil {
		return err
	}
	policy, err := d.backendTrafficPolicyRepo.GetByRouteID(route.ID)
	if err != nil || policy == nil {
		return nil
	}
	return d.backendTrafficPolicyRepo.Delete(policy.ID)
}

// applyBackendTrafficPolicy builds and applies an L4 route's stored
// BackendTrafficPolicy into the stream's namespace. HTTP and gRPC routes go
// through deployTrafficAndExtensionPolicies.
func (d *routeDeploy) applyBackendTrafficPolicy(ctx context.Context, route *models.Route, projectID uuid.UUID, namespace, gatewayID string) error {
	// Get BackendTrafficPolicy from database
	policy, err := d.backendTrafficPolicyRepo.GetByRouteID(route.ID)
	if err != nil {
		// No BackendTrafficPolicy configured for this route
		return nil
	}

	// Build BackendTrafficPolicy config for Kubernetes
	btpConfig := routeplan.BuildBackendTrafficPolicyConfigForNamespace(route, namespace, gatewayID, policy)
	if btpConfig == nil {
		return nil
	}

	// Create or update BackendTrafficPolicy in Kubernetes
	return d.k8sPolicies.UpdateBackendTrafficPolicy(ctx, projectID, btpConfig)
}

// removeBackendTrafficPolicy deletes an L4 route's BackendTrafficPolicy from
// namespace in Kubernetes (a missing object is not an error: the applier
// tolerates NotFound) and its database record.
func (d *routeDeploy) removeBackendTrafficPolicy(ctx context.Context, route *models.Route, projectID uuid.UUID, namespace string) error {
	// Check if BackendTrafficPolicy exists for this route
	policy, err := d.backendTrafficPolicyRepo.GetByRouteID(route.ID)
	if err != nil || policy == nil {
		// No BackendTrafficPolicy to delete
		return nil
	}

	// Build the backend traffic policy name
	btpName := kubernetes.BackendTrafficPolicyName(route.K8sRouteName)

	// Delete from Kubernetes
	if err := d.k8sPolicies.DeleteBackendTrafficPolicy(ctx, projectID, namespace, btpName); err != nil {
		return err
	}

	// Delete from database
	return d.backendTrafficPolicyRepo.Delete(policy.ID)
}

// deployEnvoyExtensionPolicy deploys EnvoyExtensionPolicy to Kubernetes. policy
// is the stored one, nil for none (see extensionPolicy).
func (d *routeDeploy) deployEnvoyExtensionPolicy(ctx context.Context, route *models.Route, domain *models.Domain, policy *models.EnvoyExtensionPolicy, moduleStopped bool) error {
	// Get WafPolicy from database (may be genuinely absent)
	var wafPolicy *models.WafPolicy
	wp, err := d.wafPolicyRepo.GetByRouteID(route.ID)
	switch {
	case err == nil:
		wafPolicy = wp
	case errors.Is(err, gorm.ErrRecordNotFound):
		// No WAF policy configured for this route.
	default:
		// A nil wafPolicy on failure would delete the live policy and report
		// success.
		return fmt.Errorf("load waf policy for route %s: %w", route.ID, err)
	}

	// Handle ext-proc Backend CRD lifecycle
	extProcBackendName := kubernetes.GenerateExtProcBackendName(route.ID.String())
	if policy != nil && policy.Config.ExtProc != nil {
		// Create/update ext-proc Backend CRD
		//
		// Deliberately NOT extracted to a shared builder (Phase 2H, spec §6).
		// The two ExtProcBackendConfig sites differ in owner identity -- this one
		// sets RouteID; the domain path sets DomainID with an empty RouteID -- and
		// object construction is already shared via kubernetes.BuildExtProcBackend.
		// A parameterised builder would encode two owner semantics in one
		// signature for no reduction in size.
		backendConfig := &kubernetes.ExtProcBackendConfig{
			Name:      extProcBackendName,
			Namespace: domain.Namespace,
			GatewayID: domain.ID.String(),
			RouteID:   route.ID.String(),
			Service: kubernetes.ExtProcBackendRefPolicyConfig{
				Name:      policy.Config.ExtProc.BackendRef.Name,
				Namespace: policy.Config.ExtProc.BackendRef.Namespace,
				Port:      policy.Config.ExtProc.BackendRef.Port,
			},
		}
		backend := kubernetes.BuildExtProcBackend(backendConfig)
		if backend != nil {
			if err := d.k8sBackends.UpdateBackendUnstructured(ctx, domain.ProjectID, backend); err != nil {
				return fmt.Errorf("failed to create/update ext-proc Backend: %w", err)
			}
		}
	} else {
		// Delete ext-proc Backend CRD if ext-proc was removed
		_ = d.k8sBackends.DeleteBackend(ctx, domain.ProjectID, domain.Namespace, extProcBackendName)
	}

	// Build EnvoyExtensionPolicy config for Kubernetes (merged)
	extConfig := d.assembler.buildEnvoyExtensionPolicyConfig(route, domain, policy, wafPolicy, moduleStopped)
	if extConfig == nil {
		// No extensions to deploy - delete any existing policy if present
		eepName := kubernetes.EnvoyExtensionPolicyName(route.K8sRouteName)
		// Return the delete error rather than discarding it, matching how the
		// SecurityPolicy cleanup branch returns its delete.
		return d.k8sPolicies.DeleteEnvoyExtensionPolicy(ctx, domain.ProjectID, domain.Namespace, eepName)
	}

	// Build the unstructured object
	extPolicy := kubernetes.BuildEnvoyExtensionPolicy(extConfig)
	if extPolicy == nil {
		return nil
	}

	// Create or update EnvoyExtensionPolicy in Kubernetes
	return d.k8sPolicies.UpdateEnvoyExtensionPolicy(ctx, domain.ProjectID, extPolicy)
}

// deleteEnvoyExtensionPolicy deletes EnvoyExtensionPolicy from Kubernetes
func (d *routeDeploy) deleteEnvoyExtensionPolicy(ctx context.Context, route *models.Route, domain *models.Domain) error {
	// Delete by name even without a row in the database: a WAF whose removal was
	// approved but not deployed has no row, and its policy is still live.

	// Delete ext-proc Backend CRD if it exists
	extProcBackendName := kubernetes.GenerateExtProcBackendName(route.ID.String())
	if err := d.k8sBackends.DeleteBackend(ctx, domain.ProjectID, domain.Namespace, extProcBackendName); err != nil {
		return fmt.Errorf("delete ext-proc Backend %s: %w", extProcBackendName, err)
	}

	// Build the envoy extension policy name
	eepName := kubernetes.EnvoyExtensionPolicyName(route.K8sRouteName)

	// Delete from Kubernetes (the CRD contains both Lua/Wasm and WAF configurations)
	if err := d.k8sPolicies.DeleteEnvoyExtensionPolicy(ctx, domain.ProjectID, domain.Namespace, eepName); err != nil {
		return err
	}

	// Delete EnvoyExtensionPolicy from database (WAF is deleted by CASCADE on route deletion)
	if policy, err := d.envoyExtensionPolicyRepo.GetByRouteID(route.ID); err == nil && policy != nil {
		return d.envoyExtensionPolicyRepo.Delete(policy.ID)
	}

	return nil
}
