// DomainService: YAML rendering and change previews.
//
// Rendering a domain's current manifests, and the create/settings previews that
// show what a proposed change would produce (with optional AI review). The
// manifest builders themselves live in internal/domainplan. Phase 2F Task 3.

package services

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/ai"
	"github.com/fastgateway-dev/backend-v2/internal/domainplan"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"sigs.k8s.io/yaml"
)

// DomainYAMLs contains the generated YAML manifests for a domain
type DomainYAMLs struct {
	GatewayYaml              string `json:"gatewayYaml"`
	ClientTrafficPolicyYaml  string `json:"clientTrafficPolicyYaml,omitempty"`
	BackendTrafficPolicyYaml string `json:"backendTrafficPolicyYaml,omitempty"`
	EnvoyExtensionPolicyYaml string `json:"envoyExtensionPolicyYaml,omitempty"`
}

// DomainCreatePreviewInput represents input for previewing a domain creation
type DomainCreatePreviewInput struct {
	CreateDomainInput
	Description     string `json:"description,omitempty"`
	IncludeAIReview bool   `json:"includeAIReview,omitempty"`
}

// DomainCreatePreviewResult contains the preview YAML and optional AI review for domain creation
type DomainCreatePreviewResult struct {
	ProposedGatewayYaml string           `json:"proposedGatewayYaml"`
	AIReview            *ai.ReviewResult `json:"aiReview,omitempty"`
}

// templateAnnotations resolves a domain's template annotations for the Gateway
// manifest. Returns nil when the domain has no template.
//
// FAIL-SOFT since Phase 2G (F1): a failed template lookup still builds the
// Gateway with no annotations -- annotations are not a security control, and
// the two callers of this method (GenerateYAMLs, PreviewSettingsChanges)
// cannot return an error here without a signature change, which is a real
// cost this fix chose not to pay. What changed is that the failure is no
// longer silent: it is now logged, with absence (the template was deleted,
// gorm.ErrRecordNotFound) distinguished from a genuine lookup failure so a
// domain whose template was legitimately removed does not log a scary error
// on every deploy.
//
// BEFORE Phase 2G: the error was swallowed with nothing logged at all,
// exactly as it was before Phase 2F moved this builder into
// internal/domainplan.
func (s *DomainService) templateAnnotations(domain *models.Domain) map[string]string {
	if dt := s.templateFor(domain); dt != nil {
		return map[string]string(dt.Annotations)
	}
	return nil
}

// templateFor loads a domain's template for Gateway-config assembly (listener
// resolution and annotations). Returns nil when the domain has no template or
// the lookup failed (fail-soft and logged -- see templateAnnotations).
func (s *DomainService) templateFor(domain *models.Domain) *models.DomainTemplate {
	if domain.DomainTemplateID != nil {
		dt, err := s.dtService.GetByID(*domain.DomainTemplateID)
		if err == nil && dt != nil {
			return dt
		}
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.Printf("domain %s references domain template %s which no longer exists; "+
					"deploying Gateway with no template annotations",
					domain.ID, *domain.DomainTemplateID)
			} else {
				log.Printf("failed to look up domain template %s for domain %s: %v; "+
					"deploying Gateway with no template annotations",
					*domain.DomainTemplateID, domain.ID, err)
			}
		}
	}
	return nil
}

// gatewayConfig builds the Gateway config for domain, resolving its bound
// listeners and annotations against its (looked-up) template.
func (s *DomainService) gatewayConfig(domain *models.Domain) *kubernetes.GatewayConfig {
	dt := s.templateFor(domain)
	var annotations models.Annotations
	if dt != nil {
		annotations = dt.Annotations
	}
	return domainplan.BuildGatewayConfig(domain, dt, annotations)
}

// gatewayConfigForApply builds the Gateway config for the APPLY path, failing
// closed when the domain references a template that cannot be resolved. Unlike
// gatewayConfig (used by the read-only YAML preview), it must never hand back a
// config whose listeners silently collapsed to empty because the template
// lookup errored: the listener definitions now live only on the template, so a
// missing template renders a Gateway with zero listeners, and pushing that over
// the live Gateway removes every listener and drops all traffic for the
// hostname. A domain with no template (DomainTemplateID == nil) is fine; a
// domain whose configured template errors on lookup (deleted, or a transient DB
// error) must stop the apply. GetByID returns (nil, err) in both those cases --
// never (nil, nil) -- so keying on err is exact.
func (s *DomainService) gatewayConfigForApply(domain *models.Domain) (*kubernetes.GatewayConfig, error) {
	var dt *models.DomainTemplate
	if domain.DomainTemplateID != nil {
		found, err := s.dtService.GetByID(*domain.DomainTemplateID)
		if err != nil {
			return nil, fmt.Errorf("resolve domain template %s: %w", *domain.DomainTemplateID, err)
		}
		dt = found
	}
	var annotations models.Annotations
	if dt != nil {
		annotations = dt.Annotations
	}
	return domainplan.BuildGatewayConfig(domain, dt, annotations), nil
}

// GenerateYAMLs generates the Kubernetes YAML manifests for a domain
func (s *DomainService) GenerateYAMLs(domainID uuid.UUID) (*DomainYAMLs, error) {
	domain, err := s.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, fmt.Errorf("domain not found: %w", err)
	}

	result := &DomainYAMLs{}

	// Build Gateway YAML
	gatewayObj := kubernetes.BuildGatewayObject(s.gatewayConfig(domain))
	if gatewayObj != nil {
		gatewayYaml, err := yaml.Marshal(gatewayObj.Object)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal Gateway: %w", err)
		}
		result.GatewayYaml = string(gatewayYaml)
	}

	// Build ClientTrafficPolicy YAML (if settings exist)
	settings, err := s.settingsRepo.GetByDomainID(domainID)
	if err == nil && settings != nil && !settings.Config.IsEmpty() {
		caRefs, err := s.collectCASecretRefs(domain, &settings.Config)
		if err != nil {
			return nil, fmt.Errorf("collect CA secret refs for domain %s: %w", domain.ID, err)
		}
		ctpConfig := domainplan.BuildClientTrafficPolicyConfig(domain, &settings.Config, caRefs)
		ctpObj := kubernetes.BuildClientTrafficPolicy(ctpConfig)
		if ctpObj != nil {
			ctpYaml, err := yaml.Marshal(ctpObj.Object)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal ClientTrafficPolicy: %w", err)
			}
			result.ClientTrafficPolicyYaml = string(ctpYaml)
		}
	}

	// Build BackendTrafficPolicy YAML (if domain-level BTP exists)
	btpPolicy, err := s.btpRepo.GetByDomainID(domainID)
	if err == nil && btpPolicy != nil && !btpPolicy.Config.IsEmpty() {
		btpK8sConfig := domainplan.BuildBackendTrafficPolicyConfig(domain, &btpPolicy.Config)
		if btpK8sConfig != nil {
			btpObj := kubernetes.BuildBackendTrafficPolicy(btpK8sConfig)
			if btpObj != nil {
				btpYaml, err := yaml.Marshal(btpObj.Object)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal BackendTrafficPolicy: %w", err)
				}
				result.BackendTrafficPolicyYaml = string(btpYaml)
			}
		}
	}

	// Build EnvoyExtensionPolicy YAML (if domain-level extension policy exists)
	extPolicy, err := s.extPolicyRepo.GetByDomainID(domainID)
	if err == nil && extPolicy != nil && !extPolicy.Config.IsEmpty() {
		extK8sConfig := domainplan.BuildEnvoyExtensionPolicyConfig(domain, &extPolicy.Config, s.modules.Stopped(domain.DomainTemplateID, extPolicy.Config.DynamicModule))
		if extK8sConfig != nil {
			extObj := kubernetes.BuildEnvoyExtensionPolicy(extK8sConfig)
			if extObj != nil {
				extYaml, err := yaml.Marshal(extObj.Object)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal EnvoyExtensionPolicy: %w", err)
				}
				result.EnvoyExtensionPolicyYaml = string(extYaml)
			}
		}
	}

	return result, nil
}

// PreviewCreate generates a preview of the Gateway YAML that would be created, with optional AI review
func (s *DomainService) PreviewCreate(projectID uuid.UUID, input *DomainCreatePreviewInput, userID uuid.UUID) (*DomainCreatePreviewResult, error) {
	// Parse and validate domain template
	domainTemplateID, err := uuid.Parse(input.DomainTemplateID)
	if err != nil {
		return nil, errors.New("invalid domain template ID")
	}

	dt, err := s.domainTemplateRepo.GetByID(domainTemplateID)
	if err != nil {
		return nil, errors.New("domain template not found")
	}
	if dt.ProjectID != projectID {
		return nil, errors.New("domain template does not belong to this project")
	}
	if dt.Status != models.DomainTemplateStatusActive {
		return nil, fmt.Errorf("domain template '%s' is not active (status: %s)", dt.Name, dt.Status)
	}

	// Default namespace for preview
	previewNamespace := input.Namespace
	if previewNamespace == "" {
		previewNamespace = kubernetes.FastGatewayNamespace
	}

	// Resolve the listeners the preview binds: the caller's selection (validated
	// like Create), or every hostname-routed listener when none is chosen yet
	// (mirrors the template preview).
	boundNames := input.BoundListeners
	if len(boundNames) == 0 {
		boundNames = hostnameListenerNames(dt)
	} else if err := ValidateBoundListeners(dt, boundNames); err != nil {
		return nil, err
	}

	// Build Gateway config from input + template
	k8sGatewayName := generateK8sName(input.Hostname)
	previewDomain := &models.Domain{
		K8sGatewayName:     k8sGatewayName,
		Namespace:          previewNamespace,
		K8sGatewayClass:    dt.K8sGatewayClassName,
		Hostname:           input.Hostname,
		BoundListeners:     boundNames,
		TLSSecretName:      input.TLSSecretName,
		TLSSecretNamespace: input.TLSSecretNamespace,
		DomainTemplateID:   &domainTemplateID,
	}
	gatewayConfig := domainplan.BuildGatewayConfig(previewDomain, dt, dt.Annotations)

	result := &DomainCreatePreviewResult{}

	gatewayObj := kubernetes.BuildGatewayObject(gatewayConfig)
	if gatewayObj != nil {
		gwYaml, err := yaml.Marshal(gatewayObj.Object)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal Gateway: %w", err)
		}
		result.ProposedGatewayYaml = string(gwYaml)
	}

	// AI review only when explicitly requested
	if s.aiService.IsEnabled() && input.IncludeAIReview {
		ctx := context.Background()
		description := "New domain Gateway creation"
		if input.Description != "" {
			description = input.Description
		}
		reviewReq := ai.ReviewRequest{
			Action:      "create",
			Description: description,
			ProposedYaml: &ai.YamlSet{
				Backend: result.ProposedGatewayYaml,
			},
		}
		reviewResult, err := s.aiService.Review(ctx, userID, reviewReq)
		if err != nil {
			log.Printf("AI review failed (non-fatal): %v", err)
		} else {
			result.AIReview = reviewResult
		}
	}

	return result, nil
}

// DomainSettingsPreviewInput extends UpdateDomainSettingsInput with a description for AI review
type DomainSettingsPreviewInput struct {
	UpdateDomainSettingsInput
	Description     string `json:"description,omitempty"`
	IncludeAIReview bool   `json:"includeAIReview,omitempty"`
}

// DomainSettingsPreviewResult contains diff and AI review for proposed settings changes
type DomainSettingsPreviewResult struct {
	CurrentGatewayYaml               string           `json:"currentGatewayYaml"`
	CurrentClientTrafficPolicyYaml   string           `json:"currentClientTrafficPolicyYaml"`
	ProposedClientTrafficPolicyYaml  string           `json:"proposedClientTrafficPolicyYaml"`
	CurrentBackendTrafficPolicyYaml  string           `json:"currentBackendTrafficPolicyYaml,omitempty"`
	ProposedBackendTrafficPolicyYaml string           `json:"proposedBackendTrafficPolicyYaml,omitempty"`
	CurrentEnvoyExtensionPolicyYaml  string           `json:"currentEnvoyExtensionPolicyYaml,omitempty"`
	ProposedEnvoyExtensionPolicyYaml string           `json:"proposedEnvoyExtensionPolicyYaml,omitempty"`
	AIReview                         *ai.ReviewResult `json:"aiReview,omitempty"`

	// DynamicModuleCheck is what checking a new dynamic module file found.
	DynamicModuleCheck *modulecheck.Result `json:"dynamicModuleCheck,omitempty"`
}

// PreviewSettingsChanges generates a diff and AI review for proposed domain settings changes
func (s *DomainService) PreviewSettingsChanges(domainID uuid.UUID, input *DomainSettingsPreviewInput, userID uuid.UUID) (*DomainSettingsPreviewResult, error) {
	domain, err := s.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, fmt.Errorf("domain not found: %w", err)
	}

	result := &DomainSettingsPreviewResult{}
	result.DynamicModuleCheck, err = s.checkDynamicModule(domain, input.ExtensionPolicy)
	if err != nil {
		return nil, err
	}

	// Build Gateway YAML (context, doesn't change on settings edit)
	gatewayObj := kubernetes.BuildGatewayObject(s.gatewayConfig(domain))
	if gatewayObj != nil {
		gwYaml, _ := yaml.Marshal(gatewayObj.Object)
		result.CurrentGatewayYaml = string(gwYaml)
	}

	// Build current CTP YAML
	settings, err := s.settingsRepo.GetByDomainID(domainID)
	if err == nil && settings != nil && !settings.Config.IsEmpty() {
		caRefs, err := s.collectCASecretRefs(domain, &settings.Config)
		if err != nil {
			return nil, fmt.Errorf("collect CA secret refs for domain %s: %w", domain.ID, err)
		}
		ctpConfig := domainplan.BuildClientTrafficPolicyConfig(domain, &settings.Config, caRefs)
		ctpObj := kubernetes.BuildClientTrafficPolicy(ctpConfig)
		if ctpObj != nil {
			ctpYaml, _ := yaml.Marshal(ctpObj.Object)
			result.CurrentClientTrafficPolicyYaml = string(ctpYaml)
		}
	}

	// Build proposed CTP YAML
	proposedConfig := models.DomainSettingsConfig{
		ClientConnection:  input.ClientConnection,
		Timeout:           input.Timeout,
		HTTP3:             input.HTTP3,
		TLS:               input.TLS,
		ClientIPDetection: input.ClientIPDetection,
		MTLS:              input.MTLS,
		Headers:           input.Headers,
	}
	if !proposedConfig.IsEmpty() {
		caRefs, err := s.collectCASecretRefs(domain, &proposedConfig)
		if err != nil {
			return nil, fmt.Errorf("collect CA secret refs for domain %s: %w", domain.ID, err)
		}
		ctpConfig := domainplan.BuildClientTrafficPolicyConfig(domain, &proposedConfig, caRefs)
		ctpObj := kubernetes.BuildClientTrafficPolicy(ctpConfig)
		if ctpObj != nil {
			ctpYaml, _ := yaml.Marshal(ctpObj.Object)
			result.ProposedClientTrafficPolicyYaml = string(ctpYaml)
		}
	}

	// Build current BTP YAML
	btpPolicy, err := s.btpRepo.GetByDomainID(domainID)
	if err == nil && btpPolicy != nil && !btpPolicy.Config.IsEmpty() {
		btpK8sConfig := domainplan.BuildBackendTrafficPolicyConfig(domain, &btpPolicy.Config)
		if btpK8sConfig != nil {
			btpObj := kubernetes.BuildBackendTrafficPolicy(btpK8sConfig)
			if btpObj != nil {
				btpYaml, _ := yaml.Marshal(btpObj.Object)
				result.CurrentBackendTrafficPolicyYaml = string(btpYaml)
			}
		}
	}

	// Build proposed BTP YAML
	if input.BackendTrafficPolicy != nil && !input.BackendTrafficPolicy.IsEmpty() {
		btpK8sConfig := domainplan.BuildBackendTrafficPolicyConfig(domain, input.BackendTrafficPolicy)
		if btpK8sConfig != nil {
			btpObj := kubernetes.BuildBackendTrafficPolicy(btpK8sConfig)
			if btpObj != nil {
				btpYaml, _ := yaml.Marshal(btpObj.Object)
				result.ProposedBackendTrafficPolicyYaml = string(btpYaml)
			}
		}
	}

	// Build current EnvoyExtensionPolicy YAML
	extPolicy, err := s.extPolicyRepo.GetByDomainID(domainID)
	if err == nil && extPolicy != nil && !extPolicy.Config.IsEmpty() {
		extK8sConfig := domainplan.BuildEnvoyExtensionPolicyConfig(domain, &extPolicy.Config, s.modules.Stopped(domain.DomainTemplateID, extPolicy.Config.DynamicModule))
		if extK8sConfig != nil {
			extObj := kubernetes.BuildEnvoyExtensionPolicy(extK8sConfig)
			if extObj != nil {
				extYaml, _ := yaml.Marshal(extObj.Object)
				result.CurrentEnvoyExtensionPolicyYaml = string(extYaml)
			}
		}
	}

	// Build proposed EnvoyExtensionPolicy YAML
	if input.ExtensionPolicy != nil && !input.ExtensionPolicy.IsEmpty() {
		extK8sConfig := domainplan.BuildEnvoyExtensionPolicyConfig(domain, input.ExtensionPolicy, false)
		if extK8sConfig != nil {
			extObj := kubernetes.BuildEnvoyExtensionPolicy(extK8sConfig)
			if extObj != nil {
				extYaml, _ := yaml.Marshal(extObj.Object)
				result.ProposedEnvoyExtensionPolicyYaml = string(extYaml)
			}
		}
	}

	// AI review only when explicitly requested via flag
	if input.IncludeAIReview && s.aiService.IsEnabled() {
		ctx := context.Background()
		description := "Domain settings (ClientTrafficPolicy) update"
		if input.Description != "" {
			description = input.Description
		}
		reviewReq := ai.ReviewRequest{
			Action:      "update",
			Description: description,
			CurrentYaml: &ai.YamlSet{
				Backend: result.CurrentGatewayYaml + "\n---\n" + result.CurrentClientTrafficPolicyYaml,
			},
			ProposedYaml: &ai.YamlSet{
				Backend: result.CurrentGatewayYaml + "\n---\n" + result.ProposedClientTrafficPolicyYaml,
			},
		}
		reviewResult, err := s.aiService.Review(ctx, userID, reviewReq)
		if err != nil {
			log.Printf("AI review failed (non-fatal): %v", err)
		} else {
			result.AIReview = reviewResult
		}
	}

	return result, nil
}
