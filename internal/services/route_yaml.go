package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"sigs.k8s.io/yaml"
)

// RouteYAMLs represents both HTTPRoute and SecurityPolicy YAMLs
type RouteYAMLs struct {
	HTTPRouteYAML            string `json:"httpRouteYaml"`
	SecurityPolicyYAML       string `json:"securityPolicyYaml,omitempty"`
	BackendTrafficPolicyYAML string `json:"backendTrafficPolicyYaml,omitempty"`
	EnvoyExtensionPolicyYAML string `json:"envoyExtensionPolicyYaml,omitempty"`
	BackendYAML              string `json:"backendYaml,omitempty"`
	HTTPRouteFilterYAML      string `json:"httpRouteFilterYaml,omitempty"`
	ConfigMapYAML            string `json:"configMapYaml,omitempty"`
	// Per-client API key resources (with secrets redacted)
	APIKeyClientResources []APIKeyClientResourceYAMLs `json:"apiKeyClientResources,omitempty"`
}

// APIKeyClientResourceYAMLs represents the K8s resources for a single API key client
type APIKeyClientResourceYAMLs struct {
	ClientID                 string `json:"clientId"`
	ClientName               string `json:"clientName"`
	HTTPRouteYAML            string `json:"httpRouteYaml"`
	SecurityPolicyYAML       string `json:"securityPolicyYaml"`
	BackendTrafficPolicyYAML string `json:"backendTrafficPolicyYaml,omitempty"`
	EnvoyExtensionPolicyYAML string `json:"envoyExtensionPolicyYaml,omitempty"`
}

// PreviewCreateResult represents the result of a create preview
type PreviewCreateResult struct {
	ProposedYAML                     string `json:"proposedYaml"`
	ProposedSecurityPolicyYAML       string `json:"proposedSecurityPolicyYaml,omitempty"`
	ProposedBackendTrafficPolicyYAML string `json:"proposedBackendTrafficPolicyYaml,omitempty"`
	ProposedEnvoyExtensionPolicyYAML string `json:"proposedEnvoyExtensionPolicyYaml,omitempty"`
	ProposedBackendYAML              string `json:"proposedBackendYaml,omitempty"`
	ProposedHTTPRouteFilterYAML      string `json:"proposedHttpRouteFilterYaml,omitempty"`
	ProposedConfigMapYAML            string `json:"proposedConfigMapYaml,omitempty"`

	// DynamicModuleCheck is what checking a new dynamic module file found.
	DynamicModuleCheck *modulecheck.Result `json:"dynamicModuleCheck,omitempty"`
}

// PreviewUpdateResult represents the result of an update preview
type PreviewUpdateResult struct {
	CurrentYAML                      string `json:"currentYaml"`
	ProposedYAML                     string `json:"proposedYaml"`
	CurrentSecurityPolicyYAML        string `json:"currentSecurityPolicyYaml,omitempty"`
	ProposedSecurityPolicyYAML       string `json:"proposedSecurityPolicyYaml,omitempty"`
	CurrentBackendTrafficPolicyYAML  string `json:"currentBackendTrafficPolicyYaml,omitempty"`
	ProposedBackendTrafficPolicyYAML string `json:"proposedBackendTrafficPolicyYaml,omitempty"`
	CurrentEnvoyExtensionPolicyYAML  string `json:"currentEnvoyExtensionPolicyYaml,omitempty"`
	ProposedEnvoyExtensionPolicyYAML string `json:"proposedEnvoyExtensionPolicyYaml,omitempty"`
	CurrentBackendYAML               string `json:"currentBackendYaml,omitempty"`
	ProposedBackendYAML              string `json:"proposedBackendYaml,omitempty"`
	CurrentHTTPRouteFilterYAML       string `json:"currentHttpRouteFilterYaml,omitempty"`
	ProposedHTTPRouteFilterYAML      string `json:"proposedHttpRouteFilterYaml,omitempty"`
	CurrentConfigMapYAML             string `json:"currentConfigMapYaml,omitempty"`
	ProposedConfigMapYAML            string `json:"proposedConfigMapYaml,omitempty"`

	// DynamicModuleCheck is what checking a new dynamic module file found.
	DynamicModuleCheck *modulecheck.Result `json:"dynamicModuleCheck,omitempty"`
}

// PreviewDeleteResult represents the result of a delete preview
type PreviewDeleteResult struct {
	CurrentYAML                     string `json:"currentYaml"`
	CurrentSecurityPolicyYAML       string `json:"currentSecurityPolicyYaml,omitempty"`
	CurrentBackendTrafficPolicyYAML string `json:"currentBackendTrafficPolicyYaml,omitempty"`
	CurrentEnvoyExtensionPolicyYAML string `json:"currentEnvoyExtensionPolicyYaml,omitempty"`
	CurrentBackendYAML              string `json:"currentBackendYaml,omitempty"`
	CurrentHTTPRouteFilterYAML      string `json:"currentHttpRouteFilterYaml,omitempty"`
	CurrentConfigMapYAML            string `json:"currentConfigMapYaml,omitempty"`
}

// GenerateYAML generates the Kubernetes YAML for a route
func (q *routeQuery) GenerateYAML(id uuid.UUID) (string, error) {
	route, err := q.routeRepo.GetByID(id)
	if err != nil {
		return "", err
	}

	// L4 routes have no Domain (DomainID is nil): this branch must stay ahead
	// of the *route.DomainID deref below.
	if route.IsL4() {
		return q.generateL4RouteYAML(route)
	}

	domain, err := q.domainRepo.GetByID(*route.DomainID)
	if err != nil {
		return "", err
	}

	return routeplan.GenerateHTTPRouteYAML(route, domain), nil
}

// GenerateYAMLs generates both HTTPRoute and SecurityPolicy YAML for a route
func (q *routeQuery) GenerateYAMLs(id uuid.UUID) (*RouteYAMLs, error) {
	route, err := q.routeRepo.GetByID(id)
	if err != nil {
		return nil, err
	}

	// L4 routes have no Domain and none of the HTTP-only policy resources:
	// the manifests are the TCPRoute/UDPRoute (in httpRouteYaml) and the
	// BackendTrafficPolicy deployL4 applies. Must precede the *route.DomainID deref.
	if route.IsL4() {
		return q.generateL4RouteYAMLs(route)
	}

	domain, err := q.domainRepo.GetByID(*route.DomainID)
	if err != nil {
		return nil, err
	}

	result := &RouteYAMLs{
		HTTPRouteYAML: routeplan.GenerateHTTPRouteYAML(route, domain),
	}

	// Generate SecurityPolicy YAML if exists
	// This includes CORS, OIDC, JWT, APIKeyAuth, Authorization from DB
	// plus client IP authorization from attachments
	policy, _ := q.securityPolicyRepo.GetByRouteID(id)

	// Compute authorization from IP-only client attachments
	clientAuthConfig, err := q.assembler.buildClientIPAuthorizationConfig(id)
	if err != nil {
		return nil, fmt.Errorf("build client IP authorization config for route %s: %w", id, err)
	}

	// Check if there are per-client auth clients that require deny-all on base route
	// This matches the deploy logic in deploySecurityPolicy
	hasPerClientClients := q.assembler.hasAPIKeyClientAttachments(id) || q.assembler.hasJWTClientAttachments(id) || q.assembler.hasMTLSClientAttachments(id)
	if hasPerClientClients && clientAuthConfig == nil {
		// Create a deny-all authorization (empty CIDR list with default deny)
		// This prevents unauthenticated access through the base HTTPRoute
		clientAuthConfig = &kubernetes.AuthorizationPolicyConfig{
			DefaultAction: "Deny",
			Rules:         []kubernetes.AuthorizationRulePolicyConfig{},
		}
	}

	if policy != nil || clientAuthConfig != nil {
		// Use routeplan.SecurityPolicyConfigFromDB to get full config (CORS, OIDC, JWT, APIKeyAuth, Authorization)
		var mergedConfig *kubernetes.SecurityPolicyConfig
		if policy != nil {
			mergedConfig = routeplan.SecurityPolicyConfigFromDB(route, domain, policy)
		}

		// If no DB policy but we have client auth, create a minimal config.
		// This is identity-only (name + targetRef); it goes through the same
		// assembler so those fields cannot drift away from the deploy path.
		if mergedConfig == nil && clientAuthConfig != nil {
			mergedConfig = routeplan.AssembleSecurityPolicyConfig(routeplan.SecurityPolicyAssembly{
				Route:  route,
				Domain: domain,
			})
		}

		// Merge client IP authorization if present and no DB authorization exists
		// (client mode uses client IPs, general mode uses DB authorization)
		if mergedConfig != nil && clientAuthConfig != nil && mergedConfig.Authorization == nil {
			mergedConfig.Authorization = clientAuthConfig
		}

		if mergedConfig != nil {
			securityPolicy := kubernetes.BuildSecurityPolicy(mergedConfig)
			if securityPolicy != nil {
				yamlBytes, err := yaml.Marshal(securityPolicy.Object)
				if err == nil {
					result.SecurityPolicyYAML = string(yamlBytes)
				}
			}
		}
	}

	// Generate EnvoyExtensionPolicy YAML if exists (with WAF support)
	var extPolicy *models.EnvoyExtensionPolicy
	var wafPolicy *models.WafPolicy
	extPolicy, _ = q.envoyExtensionPolicyRepo.GetByRouteID(id)
	wafPolicy, _ = q.wafPolicyRepo.GetByRouteID(id)
	if extPolicy != nil || wafPolicy != nil {
		result.EnvoyExtensionPolicyYAML = q.generateEnvoyExtensionPolicyYAMLFromDBWithWaf(route, domain, extPolicy, wafPolicy)
	}

	// Generate BackendTrafficPolicy YAML if the route has one
	btpPolicy, _ := q.backendTrafficPolicyRepo.GetByRouteID(id)
	result.BackendTrafficPolicyYAML, err = q.trafficPolicyYAML(route, domain, btpPolicy, wafConfigOf(wafPolicy))
	if err != nil {
		return nil, err
	}

	// Generate Backend CRD YAML for external backends
	result.BackendYAML = routeplan.GenerateBackendYAMLs(route, domain)

	// Generate HTTPRouteFilter and ConfigMap YAML for direct response routes
	if route.Config.DirectResponse != nil {
		result.HTTPRouteFilterYAML, result.ConfigMapYAML = routeplan.GenerateDirectResponseYAMLs(route, domain)
	}

	// Generate per-client API key resources (with secrets redacted).
	//
	// SINCE Phase 2G Task 4 fix round 1 (F-1): propagates instead of
	// swallowing categorizeClientAttachments' error. BEFORE: a base64 decode
	// failure (now a deterministic error out of S5's categorizeClientAttachments
	// fix) silently rendered NO per-client API-key resources in the preview,
	// while Deploy of the same route hard-fails on the identical error --
	// preview and deploy disagreeing is this project's #1 known defect class.
	apiKeyClientResources, err := q.generateAPIKeyClientResourceYAMLs(route, domain)
	if err != nil {
		return nil, fmt.Errorf("generate per-client API key resources for route %s: %w", id, err)
	}
	if len(apiKeyClientResources) > 0 {
		result.APIKeyClientResources = apiKeyClientResources
	}

	return result, nil
}

// generateAPIKeyClientResourceYAMLs generates YAML for per-client API key resources
// with secrets redacted for display purposes
//
// SINCE Phase 2G Task 4 fix round 1 (F-1): categorizeClientAttachments' error
// is now propagated instead of swallowed into a nil (empty) result. Its only
// caller, GenerateYAMLs, already returns (*RouteYAMLs, error).
func (q *routeQuery) generateAPIKeyClientResourceYAMLs(route *models.Route, domain *models.Domain) ([]APIKeyClientResourceYAMLs, error) {
	ctx := context.Background()

	// Categorize client attachments
	_, apiKeyOnlyClients, bothClients, err := q.assembler.categorizeClientAttachments(ctx, route.ID, domain)
	if err != nil {
		return nil, err
	}

	// Combine API key clients
	allAPIKeyClients := append(apiKeyOnlyClients, bothClients...)
	if len(allAPIKeyClients) == 0 {
		return nil, nil
	}

	// Get SecurityPolicy for this route (if any) to copy CORS config to per-client routes
	var secPolicy *models.SecurityPolicy
	secPolicy, _ = q.securityPolicyRepo.GetByRouteID(route.ID)

	var results []APIKeyClientResourceYAMLs
	for _, client := range allAPIKeyClients {
		clientResource := APIKeyClientResourceYAMLs{
			ClientID:   client.ClientID.String(),
			ClientName: client.ClientName,
		}

		// Build route YAML (HTTPRoute or GRPCRoute based on protocol)
		if route.Protocol == models.RouteProtocolGRPC {
			grpcRouteConfig := q.assembler.buildAPIKeyGRPCRouteConfig(route, domain, client)
			grpcRoute := kubernetes.BuildGRPCRouteObject(grpcRouteConfig)
			if grpcRoute != nil {
				yamlBytes, err := kubernetes.MarshalRouteYAML(grpcRoute)
				if err == nil {
					clientResource.HTTPRouteYAML = string(yamlBytes)
				}
			}
		} else {
			httpRouteConfig := q.assembler.buildAPIKeyHTTPRouteConfigRedacted(route, domain, client)
			httpRoute := kubernetes.BuildHTTPRouteObject(httpRouteConfig)
			if httpRoute != nil {
				yamlBytes, err := kubernetes.MarshalRouteYAML(httpRoute)
				if err == nil {
					clientResource.HTTPRouteYAML = string(yamlBytes)
				}
			}
		}

		// Build SecurityPolicy
		requireIP := client.EnableIP
		securityConfig := q.assembler.buildAPIKeySecurityPolicyConfig(route, domain, client, requireIP, secPolicy)
		securityPolicy := kubernetes.BuildSecurityPolicy(securityConfig)
		if securityPolicy != nil {
			yamlBytes, err := yaml.Marshal(securityPolicy.Object)
			if err == nil {
				clientResource.SecurityPolicyYAML = string(yamlBytes)
			}
		}

		// Build BackendTrafficPolicy if base BTP exists or client has rate limit
		{
			var btpPolicy *models.BackendTrafficPolicy
			btpPolicy, _ = q.backendTrafficPolicyRepo.GetByRouteID(route.ID)
			if btpPolicy != nil || client.RateLimitConfig != nil {
				routeName := route.K8sRouteName + "-ak-" + client.ClientID.String()[:8]
				clientResource.BackendTrafficPolicyYAML = routeplan.GenerateAPIKeyBackendTrafficPolicyYAML(route, domain, btpPolicy, routeName, client.RateLimitConfig)
			}
		}

		// Build EnvoyExtensionPolicy if base extension policy exists
		{
			var extPolicy *models.EnvoyExtensionPolicy
			extPolicy, _ = q.envoyExtensionPolicyRepo.GetByRouteID(route.ID)
			if extPolicy != nil {
				routeName := route.K8sRouteName + "-ak-" + client.ClientID.String()[:8]
				clientResource.EnvoyExtensionPolicyYAML = routeplan.GenerateAPIKeyEnvoyExtensionPolicyYAML(route, domain, extPolicy, routeName, q.modules.Stopped(domain.DomainTemplateID, dynamicModuleOf(extPolicy)))
			}
		}

		results = append(results, clientResource)
	}

	return results, nil
}

// PreviewCreate generates a preview of what the HTTPRoute YAML would look like for a new route
func (q *routeQuery) PreviewCreate(domainID uuid.UUID, input *CreateRouteInput) (*PreviewCreateResult, error) {
	// Validate route name format
	if !isValidK8sName(input.Name) {
		return nil, errors.New("route name must be lowercase alphanumeric with dashes only (e.g., 'user-api')")
	}

	// Verify domain exists
	domain, err := q.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, errors.New("domain not found")
	}

	// Generate a temporary route ID for preview
	tempRouteID := q.assembler.newID()
	// Safe only because input.Name was already validated by isValidK8sName above
	// (see the comment on that function) - kubernetes.RouteK8sName sanitizes
	// differently than isValidK8sName rejects, so they only agree on validated input.
	k8sRouteName := kubernetes.RouteK8sName(input.Name, tempRouteID.String())

	protocol := input.Protocol
	if protocol == "" {
		protocol = models.RouteProtocolHTTP
	}

	// Create a temporary route object for YAML generation
	tempRoute := &models.Route{
		ID:           tempRouteID,
		DomainID:     &domainID,
		TeamID:       input.TeamID,
		Name:         input.Name,
		Description:  input.Description,
		Protocol:     protocol,
		Config:       input.Config,
		K8sRouteName: k8sRouteName,
	}

	proposedYAML := routeplan.GenerateHTTPRouteYAML(tempRoute, domain)

	// Generate SecurityPolicy YAML if security features are configured
	// Note: For new routes, there are no client attachments yet, so clientCIDRs is nil
	proposedSecurityPolicyYAML := routeplan.GenerateSecurityPolicyYAML(tempRoute, domain, input.SecurityPolicy, nil)

	// Generate Backend CRD YAML for external backends
	proposedBackendYAML := routeplan.GenerateBackendYAMLs(tempRoute, domain)

	// Generate HTTPRouteFilter and ConfigMap YAML for direct response routes
	var proposedHTTPRouteFilterYAML, proposedConfigMapYAML string
	if input.Config.DirectResponse != nil {
		proposedHTTPRouteFilterYAML, proposedConfigMapYAML = routeplan.GenerateDirectResponseYAMLs(tempRoute, domain)
	}

	// Generate EnvoyExtensionPolicy YAML if configured (extension policy and/or WAF)
	if err := fillWafFailStrategy(q.wafPolicyRepo, nil, input.WafPolicy); err != nil {
		return nil, err
	}
	if err := fillWafRequestBody(q.capabilities, q.wafPolicyRepo, domain.ProjectID, nil, tempRoute.Protocol, input.WafPolicy); err != nil {
		return nil, err
	}
	if err := checkWafDirectives(input.WafPolicy); err != nil {
		return nil, err
	}
	moduleCheck, err := checkRouteDynamicModule(q.modules, q.envoyExtensionPolicyRepo, domain, nil, input.ExtensionPolicy)
	if err != nil {
		return nil, err
	}
	proposedEnvoyExtensionPolicyYAML := routeplan.GenerateEnvoyExtensionPolicyYAMLWithWaf(tempRoute, domain, input.ExtensionPolicy, input.WafPolicy, wafConfigFor(q.capabilities, domain.ProjectID, q.wafConfig))

	// Generate BackendTrafficPolicy YAML if configured, or if the WAF needs it
	proposedBackendTrafficPolicyYAML, err := q.proposedTrafficPolicyYAML(tempRoute, domain, input.BackendTrafficPolicy, input.WafPolicy)
	if err != nil {
		return nil, err
	}

	return &PreviewCreateResult{
		ProposedYAML:                     proposedYAML,
		ProposedSecurityPolicyYAML:       proposedSecurityPolicyYAML,
		ProposedBackendTrafficPolicyYAML: proposedBackendTrafficPolicyYAML,
		ProposedEnvoyExtensionPolicyYAML: proposedEnvoyExtensionPolicyYAML,
		ProposedBackendYAML:              proposedBackendYAML,
		ProposedHTTPRouteFilterYAML:      proposedHTTPRouteFilterYAML,
		ProposedConfigMapYAML:            proposedConfigMapYAML,
		DynamicModuleCheck:               moduleCheck,
	}, nil
}

// trafficPolicyYAML renders the BackendTrafficPolicy a deploy of the route gives
// the cluster, or "" for none.
func (q *routeQuery) trafficPolicyYAML(route *models.Route, domain *models.Domain, btp *models.BackendTrafficPolicy, waf *models.WafPolicyConfig) (string, error) {
	domainBTP, err := domainBufferSettings(q.backendTrafficPolicyRepo, domain.ID, waf)
	if err != nil {
		return "", err
	}
	return routeplan.GenerateRouteTrafficPolicyYAML(route, domain, btp, waf, domainBTP), nil
}

// proposedTrafficPolicyYAML is trafficPolicyYAML for settings that are not saved
// yet.
func (q *routeQuery) proposedTrafficPolicyYAML(route *models.Route, domain *models.Domain, btp *routeplan.BackendTrafficPolicyInput, waf *routeplan.WafPolicyInput) (string, error) {
	var policy *models.BackendTrafficPolicy
	if btp != nil {
		policy = &models.BackendTrafficPolicy{Config: models.BackendTrafficPolicyConfig(*btp)}
	}
	var wafConfig *models.WafPolicyConfig
	if waf != nil {
		config := waf.ToConfig()
		wafConfig = &config
	}
	return q.trafficPolicyYAML(route, domain, policy, wafConfig)
}

// PreviewUpdate generates a preview comparing current and proposed HTTPRoute YAML
func (q *routeQuery) PreviewUpdate(routeID uuid.UUID, input *UpdateRouteInput) (*PreviewUpdateResult, error) {
	// Get existing route
	route, err := q.routeRepo.GetByID(routeID)
	if err != nil {
		return nil, errors.New("route not found")
	}

	// L4 routes have no Domain; must precede the *route.DomainID deref.
	if route.IsL4() {
		return q.previewUpdateL4(route, input)
	}

	// Get domain
	domain, err := q.domainRepo.GetByID(*route.DomainID)
	if err != nil {
		return nil, errors.New("domain not found")
	}

	// Generate current YAML (with existing config)
	currentYAML := routeplan.GenerateHTTPRouteYAML(route, domain)

	// Get current SecurityPolicy from database (if any)
	var currentSecurityPolicyYAML string
	currentPolicy, _ := q.securityPolicyRepo.GetByRouteID(routeID)
	if currentPolicy != nil {
		currentSecurityPolicyYAML = routeplan.GenerateSecurityPolicyYAMLFromDB(route, domain, currentPolicy)
	}

	// Get current EnvoyExtensionPolicy and WafPolicy from database (if any)
	var currentEnvoyExtensionPolicyYAML string
	var currentExtPolicy *models.EnvoyExtensionPolicy
	var currentWafPolicy *models.WafPolicy
	currentExtPolicy, _ = q.envoyExtensionPolicyRepo.GetByRouteID(routeID)
	currentWafPolicy, _ = q.wafPolicyRepo.GetByRouteID(routeID)
	if currentExtPolicy != nil || currentWafPolicy != nil {
		currentEnvoyExtensionPolicyYAML = q.generateEnvoyExtensionPolicyYAMLFromDBWithWaf(route, domain, currentExtPolicy, currentWafPolicy)
	}

	// Get current BackendTrafficPolicy from database (if any)
	currentBtpPolicy, _ := q.backendTrafficPolicyRepo.GetByRouteID(routeID)
	currentBackendTrafficPolicyYAML, err := q.trafficPolicyYAML(route, domain, currentBtpPolicy, wafConfigOf(currentWafPolicy))
	if err != nil {
		return nil, err
	}

	// Create a copy of the route with updated config for proposed YAML
	proposedRoute := &models.Route{
		ID:           route.ID,
		DomainID:     route.DomainID,
		TeamID:       route.TeamID,
		Name:         route.Name,
		Description:  input.Description,
		Protocol:     route.Protocol,
		Config:       input.Config,
		K8sRouteName: route.K8sRouteName,
	}
	if input.Description == "" {
		proposedRoute.Description = route.Description
	}

	proposedYAML := routeplan.GenerateHTTPRouteYAML(proposedRoute, domain)

	// Collect client CIDRs from existing attachments for preview
	clientCIDRs, err := q.assembler.collectClientIPCIDRs(routeID)
	if err != nil {
		return nil, fmt.Errorf("collect client IP CIDRs for route %s: %w", routeID, err)
	}

	// Generate proposed SecurityPolicy YAML if security features are configured
	// Include client CIDRs to show the full merged result
	proposedSecurityPolicyYAML := routeplan.GenerateSecurityPolicyYAML(proposedRoute, domain, input.SecurityPolicy, clientCIDRs)

	// Generate Backend CRD YAML for external backends (current and proposed)
	currentBackendYAML := routeplan.GenerateBackendYAMLs(route, domain)
	proposedBackendYAML := routeplan.GenerateBackendYAMLs(proposedRoute, domain)

	// Generate HTTPRouteFilter and ConfigMap YAML for direct response routes (current and proposed)
	var currentHTTPRouteFilterYAML, currentConfigMapYAML string
	if route.Config.DirectResponse != nil {
		currentHTTPRouteFilterYAML, currentConfigMapYAML = routeplan.GenerateDirectResponseYAMLs(route, domain)
	}
	var proposedHTTPRouteFilterYAML, proposedConfigMapYAML string
	if input.Config.DirectResponse != nil {
		proposedHTTPRouteFilterYAML, proposedConfigMapYAML = routeplan.GenerateDirectResponseYAMLs(proposedRoute, domain)
	}

	// Generate proposed EnvoyExtensionPolicy YAML if configured (extension policy and/or WAF)
	if err := fillWafFailStrategy(q.wafPolicyRepo, &routeID, input.WafPolicy); err != nil {
		return nil, err
	}
	if err := fillWafRequestBody(q.capabilities, q.wafPolicyRepo, domain.ProjectID, &routeID, route.Protocol, input.WafPolicy); err != nil {
		return nil, err
	}
	if err := checkWafDirectives(input.WafPolicy); err != nil {
		return nil, err
	}
	moduleCheck, err := checkRouteDynamicModule(q.modules, q.envoyExtensionPolicyRepo, domain, &routeID, input.ExtensionPolicy)
	if err != nil {
		return nil, err
	}
	proposedEnvoyExtensionPolicyYAML := routeplan.GenerateEnvoyExtensionPolicyYAMLWithWaf(proposedRoute, domain, input.ExtensionPolicy, input.WafPolicy, wafConfigFor(q.capabilities, domain.ProjectID, q.wafConfig))

	// Generate proposed BackendTrafficPolicy YAML if configured, or if the WAF needs it
	proposedBackendTrafficPolicyYAML, err := q.proposedTrafficPolicyYAML(proposedRoute, domain, input.BackendTrafficPolicy, input.WafPolicy)
	if err != nil {
		return nil, err
	}

	return &PreviewUpdateResult{
		CurrentYAML:                      currentYAML,
		ProposedYAML:                     proposedYAML,
		CurrentSecurityPolicyYAML:        currentSecurityPolicyYAML,
		ProposedSecurityPolicyYAML:       proposedSecurityPolicyYAML,
		CurrentBackendTrafficPolicyYAML:  currentBackendTrafficPolicyYAML,
		ProposedBackendTrafficPolicyYAML: proposedBackendTrafficPolicyYAML,
		CurrentEnvoyExtensionPolicyYAML:  currentEnvoyExtensionPolicyYAML,
		ProposedEnvoyExtensionPolicyYAML: proposedEnvoyExtensionPolicyYAML,
		CurrentBackendYAML:               currentBackendYAML,
		ProposedBackendYAML:              proposedBackendYAML,
		CurrentHTTPRouteFilterYAML:       currentHTTPRouteFilterYAML,
		ProposedHTTPRouteFilterYAML:      proposedHTTPRouteFilterYAML,
		CurrentConfigMapYAML:             currentConfigMapYAML,
		ProposedConfigMapYAML:            proposedConfigMapYAML,
		DynamicModuleCheck:               moduleCheck,
	}, nil
}

// PreviewDelete generates a preview of what will be deleted
func (q *routeQuery) PreviewDelete(routeID uuid.UUID) (*PreviewDeleteResult, error) {
	// Get existing route
	route, err := q.routeRepo.GetByID(routeID)
	if err != nil {
		return nil, errors.New("route not found")
	}

	// L4 routes have no Domain; must precede the *route.DomainID deref. The
	// delete deploy removes the route's BackendTrafficPolicy and
	// SecurityPolicy too, so the preview shows them.
	if route.IsL4() {
		yamls, err := q.generateL4RouteYAMLs(route)
		if err != nil {
			return nil, err
		}
		return &PreviewDeleteResult{
			CurrentYAML:                     yamls.HTTPRouteYAML,
			CurrentSecurityPolicyYAML:       yamls.SecurityPolicyYAML,
			CurrentBackendTrafficPolicyYAML: yamls.BackendTrafficPolicyYAML,
		}, nil
	}

	// Get domain
	domain, err := q.domainRepo.GetByID(*route.DomainID)
	if err != nil {
		return nil, errors.New("domain not found")
	}

	// Generate current YAML
	currentYAML := routeplan.GenerateHTTPRouteYAML(route, domain)

	// Get current SecurityPolicy from database (if any)
	var currentSecurityPolicyYAML string
	currentPolicy, _ := q.securityPolicyRepo.GetByRouteID(routeID)
	if currentPolicy != nil {
		currentSecurityPolicyYAML = routeplan.GenerateSecurityPolicyYAMLFromDB(route, domain, currentPolicy)
	}

	// Get current EnvoyExtensionPolicy and WafPolicy from database (if any)
	var currentEnvoyExtensionPolicyYAML string
	var currentExtPolicy *models.EnvoyExtensionPolicy
	var currentWafPolicy *models.WafPolicy
	currentExtPolicy, _ = q.envoyExtensionPolicyRepo.GetByRouteID(routeID)
	currentWafPolicy, _ = q.wafPolicyRepo.GetByRouteID(routeID)
	if currentExtPolicy != nil || currentWafPolicy != nil {
		currentEnvoyExtensionPolicyYAML = q.generateEnvoyExtensionPolicyYAMLFromDBWithWaf(route, domain, currentExtPolicy, currentWafPolicy)
	}

	// Get current BackendTrafficPolicy from database (if any)
	currentBtpPolicy, _ := q.backendTrafficPolicyRepo.GetByRouteID(routeID)
	currentBackendTrafficPolicyYAML, err := q.trafficPolicyYAML(route, domain, currentBtpPolicy, wafConfigOf(currentWafPolicy))
	if err != nil {
		return nil, err
	}

	// Generate Backend CRD YAML for external backends
	currentBackendYAML := routeplan.GenerateBackendYAMLs(route, domain)

	// Generate HTTPRouteFilter and ConfigMap YAML for direct response routes
	var currentHTTPRouteFilterYAML, currentConfigMapYAML string
	if route.Config.DirectResponse != nil {
		currentHTTPRouteFilterYAML, currentConfigMapYAML = routeplan.GenerateDirectResponseYAMLs(route, domain)
	}

	return &PreviewDeleteResult{
		CurrentYAML:                     currentYAML,
		CurrentSecurityPolicyYAML:       currentSecurityPolicyYAML,
		CurrentBackendTrafficPolicyYAML: currentBackendTrafficPolicyYAML,
		CurrentEnvoyExtensionPolicyYAML: currentEnvoyExtensionPolicyYAML,
		CurrentBackendYAML:              currentBackendYAML,
		CurrentHTTPRouteFilterYAML:      currentHTTPRouteFilterYAML,
		CurrentConfigMapYAML:            currentConfigMapYAML,
	}, nil
}

// generateEnvoyExtensionPolicyYAMLFromDBWithWaf generates EnvoyExtensionPolicy YAML from database models with WAF support
func (q *routeQuery) generateEnvoyExtensionPolicyYAMLFromDBWithWaf(route *models.Route, domain *models.Domain, policy *models.EnvoyExtensionPolicy, wafPolicy *models.WafPolicy) string {
	// Use buildEnvoyExtensionPolicyConfig which already handles WAF merging
	config := q.assembler.buildEnvoyExtensionPolicyConfig(route, domain, policy, wafPolicy, q.modules.Stopped(domain.DomainTemplateID, dynamicModuleOf(policy)))
	if config == nil {
		return ""
	}

	// Build the EnvoyExtensionPolicy object
	extensionPolicy := kubernetes.BuildEnvoyExtensionPolicy(config)
	if extensionPolicy == nil {
		return ""
	}

	// Marshal to YAML
	yamlBytes, err := yaml.Marshal(extensionPolicy.Object)
	if err != nil {
		return fmt.Sprintf("# Error generating EnvoyExtensionPolicy YAML: %v", err)
	}

	return string(yamlBytes)
}

// generateL4RouteYAML renders the TCPRoute/UDPRoute (v1 or v1alpha2) for an L4 route.
// The route's Stream (not a Domain) supplies the namespace and parent Gateway.
func (q *routeQuery) generateL4RouteYAML(route *models.Route) (string, error) {
	stream, err := q.l4Stream(route)
	if err != nil {
		return "", err
	}
	return q.renderL4RouteYAML(route, stream)
}

// l4Stream loads the Stream an L4 route belongs to.
func (q *routeQuery) l4Stream(route *models.Route) (*models.Stream, error) {
	if route.StreamID == nil {
		return nil, fmt.Errorf("L4 route %s has no stream", route.ID)
	}
	stream, err := q.streams.GetByID(*route.StreamID)
	if err != nil {
		return nil, fmt.Errorf("failed to load stream for L4 route: %w", err)
	}
	return stream, nil
}

// renderL4RouteYAML renders route's TCPRoute/UDPRoute on stream through the
// deploy builders (routeplan.BuildTCPRouteConfig / BuildUDPRouteConfig and
// kubernetes.BuildTCPRouteObject / BuildUDPRouteObject).
func (q *routeQuery) renderL4RouteYAML(route *models.Route, stream *models.Stream) (string, error) {
	// Match what deploy applies: v1 when the project's cluster supports it.
	apiVersion := "gateway.networking.k8s.io/v1alpha2"
	if q.capabilities.Has(context.Background(), stream.ProjectID, capabilities.CapL4RouteV1) {
		apiVersion = "gateway.networking.k8s.io/v1"
	}

	var obj any
	switch route.Protocol {
	case models.RouteProtocolTCP:
		obj = kubernetes.BuildTCPRouteObject(routeplan.BuildTCPRouteConfig(*route, *stream), apiVersion)
	case models.RouteProtocolUDP:
		obj = kubernetes.BuildUDPRouteObject(routeplan.BuildUDPRouteConfig(*route, *stream), apiVersion)
	default:
		return "", fmt.Errorf("unsupported L4 protocol %q", route.Protocol)
	}

	yamlBytes, err := kubernetes.MarshalRouteYAML(obj)
	if err != nil {
		return "", fmt.Errorf("marshal L4 route YAML: %w", err)
	}
	return string(yamlBytes), nil
}

// previewUpdateL4 compares the current and proposed TCPRoute/UDPRoute,
// BackendTrafficPolicy and SecurityPolicy of an L4 route: current from the
// route and its stored policy, proposed from the input (the config and policy
// an update would persist).
func (q *routeQuery) previewUpdateL4(route *models.Route, input *UpdateRouteInput) (*PreviewUpdateResult, error) {
	stream, err := q.l4Stream(route)
	if err != nil {
		return nil, err
	}
	currentYAML, err := q.renderL4RouteYAML(route, stream)
	if err != nil {
		return nil, err
	}
	stored, err := q.storedBackendTrafficPolicy(route.ID)
	if err != nil {
		return nil, err
	}
	currentBTP, err := generateL4BackendTrafficPolicyYAML(route, stream, stored)
	if err != nil {
		return nil, err
	}

	currentSP, err := generateL4SecurityPolicyYAML(route, stream)
	if err != nil {
		return nil, err
	}

	proposed := *route
	proposed.Config = input.Config
	if input.Description != "" {
		proposed.Description = input.Description
	}
	proposedYAML, err := q.renderL4RouteYAML(&proposed, stream)
	if err != nil {
		return nil, err
	}
	proposedBTP, err := generateL4BackendTrafficPolicyYAML(&proposed, stream, l4PolicyFromConfig(&proposed, btpConfigFromInput(input.BackendTrafficPolicy)))
	if err != nil {
		return nil, err
	}

	proposedSP, err := generateL4SecurityPolicyYAML(&proposed, stream)
	if err != nil {
		return nil, err
	}

	return &PreviewUpdateResult{
		CurrentYAML:                      currentYAML,
		ProposedYAML:                     proposedYAML,
		CurrentSecurityPolicyYAML:        currentSP,
		ProposedSecurityPolicyYAML:       proposedSP,
		CurrentBackendTrafficPolicyYAML:  currentBTP,
		ProposedBackendTrafficPolicyYAML: proposedBTP,
	}, nil
}
