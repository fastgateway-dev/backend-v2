package services

import (
	"encoding/json"
	"fmt"

	approvalpkg "github.com/fastgateway-dev/backend-v2/internal/approval"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
)

func marshalRouteSnapshot(config *models.RouteConfig, sp *models.SecurityPolicyConfig, btp *models.BackendTrafficPolicyConfig, eep *models.EnvoyExtensionPolicyConfig, waf *models.WafPolicyConfig) json.RawMessage {
	out, _ := json.Marshal(models.RouteApprovalSnapshot{
		RouteConfig:          config,
		SecurityPolicy:       sp,
		BackendTrafficPolicy: btp,
		EnvoyExtensionPolicy: eep,
		WafPolicy:            waf,
	})
	return out
}

// updateApprovalSnapshots carries the proposed and previous policy configs
// for submitUpdateApproval by name, so proposed/previous cannot be swapped
// at the call site without the compiler catching a field mismatch.
type updateApprovalSnapshots struct {
	ProposedSecurityPolicy       *models.SecurityPolicyConfig
	ProposedBackendTrafficPolicy *models.BackendTrafficPolicyConfig
	ProposedEnvoyExtensionPolicy *models.EnvoyExtensionPolicyConfig
	ProposedWafPolicy            *models.WafPolicyConfig

	PreviousConfig               models.RouteConfig
	PreviousSecurityPolicy       *models.SecurityPolicyConfig
	PreviousBackendTrafficPolicy *models.BackendTrafficPolicyConfig
	PreviousEnvoyExtensionPolicy *models.EnvoyExtensionPolicyConfig
	PreviousWafPolicy            *models.WafPolicyConfig
}

// persistCreatePolicies creates the SecurityPolicy, BackendTrafficPolicy,
// EnvoyExtensionPolicy, and WafPolicy records for a newly created route.
func (w *routeWrite) persistCreatePolicies(route *models.Route, projectID uuid.UUID, securityMode models.SecurityMode, input *CreateRouteInput) error {
	// Create SecurityPolicy if provided
	if input.SecurityPolicy != nil {
		spConfig := models.SecurityPolicyConfig{
			CORS: input.SecurityPolicy.CORS,
		}
		if securityMode == models.SecurityModeGeneral {
			spConfig.Authorization = routeplan.BuildAuthorizationConfigFromInput(input.SecurityPolicy.Authorization)
			spConfig.APIKeyAuth = routeplan.BuildAPIKeyAuthConfigFromInput(input.SecurityPolicy.APIKeyAuth)
			spConfig.JWT = routeplan.BuildJWTConfigFromInput(input.SecurityPolicy.JWT)
			spConfig.OIDC = routeplan.BuildOIDCConfigFromInput(input.SecurityPolicy.OIDC)
		}
		// ExtAuth is allowed in both modes
		spConfig.ExtAuth = input.SecurityPolicy.ExtAuth
		securityPolicy := &models.SecurityPolicy{
			RouteID:   route.ID,
			ProjectID: projectID,
			Config:    spConfig,
		}
		if err := w.securityPolicyRepo.Create(securityPolicy); err != nil {
			return fmt.Errorf("failed to create security policy: %w", err)
		}
	}

	// Create BackendTrafficPolicy if provided
	if input.BackendTrafficPolicy != nil && input.BackendTrafficPolicy.HasContent() {
		backendTrafficPolicy := &models.BackendTrafficPolicy{
			RouteID:   &route.ID,
			ProjectID: projectID,
			Config: models.BackendTrafficPolicyConfig{
				Compression:      input.BackendTrafficPolicy.Compression,
				Retry:            input.BackendTrafficPolicy.Retry,
				LoadBalancer:     input.BackendTrafficPolicy.LoadBalancer,
				CircuitBreaker:   input.BackendTrafficPolicy.CircuitBreaker,
				HealthCheck:      input.BackendTrafficPolicy.HealthCheck,
				FaultInjection:   input.BackendTrafficPolicy.FaultInjection,
				RateLimit:        input.BackendTrafficPolicy.RateLimit,
				RequestBuffer:    input.BackendTrafficPolicy.RequestBuffer,
				ResponseOverride: input.BackendTrafficPolicy.ResponseOverride,
				Timeout:          input.BackendTrafficPolicy.Timeout,
			},
		}
		if err := w.backendTrafficPolicyRepo.Create(backendTrafficPolicy); err != nil {
			return fmt.Errorf("failed to create backend traffic policy: %w", err)
		}
	}

	// Create EnvoyExtensionPolicy if provided
	if input.ExtensionPolicy != nil && input.ExtensionPolicy.HasContent() {
		extensionPolicy := &models.EnvoyExtensionPolicy{
			RouteID:   &route.ID,
			ProjectID: projectID,
			Config: models.EnvoyExtensionPolicyConfig{
				Lua:     input.ExtensionPolicy.Lua,
				Wasm:    input.ExtensionPolicy.Wasm,
				ExtProc: input.ExtensionPolicy.ExtProc,
			},
		}
		if err := w.envoyExtensionPolicyRepo.Create(extensionPolicy); err != nil {
			return fmt.Errorf("failed to create envoy extension policy: %w", err)
		}
	}

	// Create WAF policy if provided
	if input.WafPolicy != nil {
		wafConfig := input.WafPolicy.ToConfig()
		if err := wafConfig.Validate(); err != nil {
			return fmt.Errorf("invalid WAF policy config: %w", err)
		}

		wafPolicy := &models.WafPolicy{
			RouteID:   route.ID,
			ProjectID: projectID,
			Config:    wafConfig,
		}
		if err := w.wafPolicyRepo.Create(wafPolicy); err != nil {
			return fmt.Errorf("failed to create WAF policy: %w", err)
		}
	}

	return nil
}

// persistUpdatePolicies updates or creates the SecurityPolicy,
// BackendTrafficPolicy, EnvoyExtensionPolicy, and WafPolicy records for an
// updated route.
func (w *routeWrite) persistUpdatePolicies(route *models.Route, projectID uuid.UUID, input *UpdateRouteInput) error {
	// Update or create SecurityPolicy if provided
	if input.SecurityPolicy != nil {
		spConfig := models.SecurityPolicyConfig{
			CORS: input.SecurityPolicy.CORS,
		}
		if route.SecurityMode == models.SecurityModeGeneral || route.SecurityMode == "" {
			spConfig.Authorization = routeplan.BuildAuthorizationConfigFromInput(input.SecurityPolicy.Authorization)
			spConfig.APIKeyAuth = routeplan.BuildAPIKeyAuthConfigFromInput(input.SecurityPolicy.APIKeyAuth)
			spConfig.JWT = routeplan.BuildJWTConfigFromInput(input.SecurityPolicy.JWT)
			spConfig.OIDC = routeplan.BuildOIDCConfigFromInput(input.SecurityPolicy.OIDC)
		}
		// ExtAuth is allowed in both modes
		spConfig.ExtAuth = input.SecurityPolicy.ExtAuth
		securityPolicy := &models.SecurityPolicy{
			RouteID:   route.ID,
			ProjectID: projectID,
			Config:    spConfig,
		}
		if err := w.securityPolicyRepo.Upsert(securityPolicy); err != nil {
			return fmt.Errorf("failed to update security policy: %w", err)
		}
	} else if input.SecurityPolicy == nil {
		// If SecurityPolicy is explicitly nil, delete existing one
		_ = w.securityPolicyRepo.DeleteByRouteID(route.ID)
	}

	// Update or create BackendTrafficPolicy if provided
	if input.BackendTrafficPolicy != nil && input.BackendTrafficPolicy.HasContent() {
		backendTrafficPolicy := &models.BackendTrafficPolicy{
			RouteID:   &route.ID,
			ProjectID: projectID,
			Config: models.BackendTrafficPolicyConfig{
				Compression:      input.BackendTrafficPolicy.Compression,
				Retry:            input.BackendTrafficPolicy.Retry,
				LoadBalancer:     input.BackendTrafficPolicy.LoadBalancer,
				CircuitBreaker:   input.BackendTrafficPolicy.CircuitBreaker,
				HealthCheck:      input.BackendTrafficPolicy.HealthCheck,
				FaultInjection:   input.BackendTrafficPolicy.FaultInjection,
				RateLimit:        input.BackendTrafficPolicy.RateLimit,
				RequestBuffer:    input.BackendTrafficPolicy.RequestBuffer,
				ResponseOverride: input.BackendTrafficPolicy.ResponseOverride,
				Timeout:          input.BackendTrafficPolicy.Timeout,
			},
		}
		if err := w.backendTrafficPolicyRepo.Upsert(backendTrafficPolicy); err != nil {
			return fmt.Errorf("failed to update backend traffic policy: %w", err)
		}
	} else if input.BackendTrafficPolicy == nil || !input.BackendTrafficPolicy.HasContent() {
		// If BackendTrafficPolicy is explicitly nil or has no content, delete existing one
		_ = w.backendTrafficPolicyRepo.DeleteByRouteID(route.ID)
	}

	// Update or create EnvoyExtensionPolicy if provided
	if input.ExtensionPolicy != nil && input.ExtensionPolicy.HasContent() {
		extensionPolicy := &models.EnvoyExtensionPolicy{
			RouteID:   &route.ID,
			ProjectID: projectID,
			Config: models.EnvoyExtensionPolicyConfig{
				Lua:     input.ExtensionPolicy.Lua,
				Wasm:    input.ExtensionPolicy.Wasm,
				ExtProc: input.ExtensionPolicy.ExtProc,
			},
		}
		if err := w.envoyExtensionPolicyRepo.Upsert(extensionPolicy); err != nil {
			return fmt.Errorf("failed to update envoy extension policy: %w", err)
		}
	} else if input.ExtensionPolicy == nil || !input.ExtensionPolicy.HasContent() {
		// If ExtensionPolicy is explicitly nil or has no content, delete existing one
		_ = w.envoyExtensionPolicyRepo.DeleteByRouteID(route.ID)
	}

	// Update WAF policy if provided
	if input.WafPolicy != nil {
		wafConfig := input.WafPolicy.ToConfig()
		if err := wafConfig.Validate(); err != nil {
			return fmt.Errorf("invalid WAF policy config: %w", err)
		}

		wafPolicy := &models.WafPolicy{
			RouteID:   route.ID,
			ProjectID: projectID,
			Config:    wafConfig,
		}
		if err := w.wafPolicyRepo.Upsert(wafPolicy); err != nil {
			return fmt.Errorf("failed to update WAF policy: %w", err)
		}
	}
	// An update without a WAF removes the one the route has, but only once it is
	// approved: see OnApproved.

	return nil
}

func (w *routeWrite) submitCreateApproval(route *models.Route, projectID uuid.UUID, input *CreateRouteInput, createdBy uuid.UUID, snapshotSP *models.SecurityPolicyConfig, snapshotBTP *models.BackendTrafficPolicyConfig, snapshotEEP *models.EnvoyExtensionPolicyConfig, snapshotWaf *models.WafPolicyConfig) (*models.Approval, bool, error) {
	// Check if approvals are disabled for this project
	project, err := w.projectRepo.GetByID(projectID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to check project approval settings: %w", err)
	}

	configSnapshot := marshalRouteSnapshot(&input.Config, snapshotSP, snapshotBTP, snapshotEEP, snapshotWaf)
	spec := approvalpkg.Spec{
		ProjectID:         projectID,
		EntityType:        models.ApprovalEntityRoute,
		EntityID:          route.ID,
		Action:            models.ApprovalActionCreate,
		ConfigSnapshot:    configSnapshot,
		SubmittedBy:       createdBy,
		ChangeDescription: input.ChangeDescription,
		AIReview:          input.AIReview,
	}
	if !project.ApprovalEnabled {
		if err := w.persistCreatePolicies(route, projectID, route.SecurityMode, input); err != nil {
			return nil, false, err
		}
		return nil, true, w.approveWithoutReview(models.SiteRouteCreateFastPath, route, spec, "route created, project approvals disabled")
	}

	// Submit plans the stages and persists the approval; the service no
	// longer builds either.
	approval, err := w.approvals.Submit(spec)
	if err != nil {
		return nil, false, err
	}

	return approval, false, nil
}

func (w *routeWrite) submitUpdateApproval(route *models.Route, projectID uuid.UUID, input *UpdateRouteInput, submittedBy uuid.UUID, snaps updateApprovalSnapshots) (*models.Approval, bool, error) {
	// Check if approvals are disabled for this project
	project, err := w.projectRepo.GetByID(projectID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to check project approval settings: %w", err)
	}

	configSnapshot := marshalRouteSnapshot(&input.Config, snaps.ProposedSecurityPolicy, snaps.ProposedBackendTrafficPolicy, snaps.ProposedEnvoyExtensionPolicy, snaps.ProposedWafPolicy)

	// Build previous config snapshot
	prevConfigSnapshot := marshalRouteSnapshot(&snaps.PreviousConfig, snaps.PreviousSecurityPolicy, snaps.PreviousBackendTrafficPolicy, snaps.PreviousEnvoyExtensionPolicy, snaps.PreviousWafPolicy)

	spec := approvalpkg.Spec{
		ProjectID:         projectID,
		EntityType:        models.ApprovalEntityRoute,
		EntityID:          route.ID,
		Action:            models.ApprovalActionUpdate,
		ConfigSnapshot:    configSnapshot,
		PreviousConfig:    prevConfigSnapshot,
		SubmittedBy:       submittedBy,
		ChangeDescription: input.ChangeDescription,
		AIReview:          input.AIReview,
	}
	if !project.ApprovalEnabled {
		if err := w.persistUpdatePolicies(route, projectID, input); err != nil {
			return nil, false, err
		}
		return nil, true, w.approveWithoutReview(models.SiteRouteUpdateFastPath, route, spec, "route update submitted, project approvals disabled")
	}

	approval, err := w.approvals.Submit(spec)
	if err != nil {
		return nil, false, err
	}

	return approval, false, nil
}

func (w *routeWrite) submitDeleteApproval(route *models.Route, projectID uuid.UUID, submittedBy uuid.UUID, deletePrevSP *models.SecurityPolicyConfig, deletePrevBTP *models.BackendTrafficPolicyConfig, deletePrevEEP *models.EnvoyExtensionPolicyConfig, deletePrevWaf *models.WafPolicyConfig) (*models.Approval, bool, error) {
	// Check if approvals are disabled for this project
	project, err := w.projectRepo.GetByID(projectID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to check project approval settings: %w", err)
	}

	// Build config snapshot (current config being deleted)
	configSnapshot := marshalRouteSnapshot(&route.Config, deletePrevSP, deletePrevBTP, deletePrevEEP, deletePrevWaf)

	spec := approvalpkg.Spec{
		ProjectID:      projectID,
		EntityType:     models.ApprovalEntityRoute,
		EntityID:       route.ID,
		Action:         models.ApprovalActionDelete,
		ConfigSnapshot: configSnapshot,
		SubmittedBy:    submittedBy,
	}
	if !project.ApprovalEnabled {
		return nil, true, w.approveWithoutReview(models.SiteRouteDeleteFastPath, route, spec, "route deletion submitted, project approvals disabled")
	}

	approval, err := w.approvals.Submit(spec)
	if err != nil {
		return nil, false, err
	}

	return approval, false, nil
}
