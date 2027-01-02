// DomainService: gateway-agnostic domain settings.
//
// Reading and writing a domain's settings record, and translating the
// ClientTrafficPolicy half of those settings onto the cluster. The
// BackendTrafficPolicy and EnvoyExtensionPolicy halves are applied by
// domain_deploy.go. Phase 2F Task 3.

package services

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/domainplan"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrInvalidDomainSettings marks an UpdateDomainSettings failure caused by the
// input itself, so callers can report it as a client error.
var ErrInvalidDomainSettings = errors.New("invalid domain settings")

// ErrHTTP3WithMTLSOnEG17 rejects HTTP/3 with mutual TLS where Envoy Gateway is
// too old to serve it.
var ErrHTTP3WithMTLSOnEG17 = errors.New("HTTP/3 can't be combined with mutual TLS on Envoy Gateway 1.7: Envoy rejects the HTTP/3 listener. Turn one of them off, or upgrade to Envoy Gateway 1.8 or later.")

var (
	errMLDSAWithoutMTLS             = errors.New("ML-DSA client certificates need mutual TLS to be on.")
	errMLDSAWithSignatureAlgorithms = errors.New("Remove the custom signature algorithms to use ML-DSA client certificates: they would replace them.")
)

// UpdateDomainSettingsInput represents input for updating domain settings
type UpdateDomainSettingsInput struct {
	ClientConnection     *models.ClientConnectionConfig     `json:"clientConnection,omitempty"`
	Timeout              *models.TimeoutConfig              `json:"timeout,omitempty"`
	HTTP3                *models.HTTP3Config                `json:"http3,omitempty"`
	TLS                  *models.TLSSettingsConfig          `json:"tls,omitempty"`
	ClientIPDetection    *models.ClientIPDetectionConfig    `json:"clientIPDetection,omitempty"`
	MTLS                 *models.DomainMTLSConfig           `json:"mtls,omitempty"`
	Headers              *models.DomainHeadersConfig        `json:"headers,omitempty"`
	BackendTrafficPolicy *models.BackendTrafficPolicyConfig `json:"backendTrafficPolicy,omitempty"`
	ExtensionPolicy      *models.EnvoyExtensionPolicyConfig `json:"extensionPolicy,omitempty"`
}

// GetDomainSettings gets the settings for a domain
func (s *DomainService) GetDomainSettings(domainID uuid.UUID) (*models.DomainSettings, error) {
	return s.settingsRepo.GetByDomainID(domainID)
}

// UpdateDomainSettings updates the settings for a domain
// This is the gateway-agnostic API - internally translates to gateway-specific resources
//
// The second return value carries operator-facing warnings about the
// settings just written: the mTLS no-CA-available warning
// (mtls-warning-brief.md, Change 1) and the HTTP/3 with mutual TLS warning. It is nil whenever there is nothing to
// warn about, following the house pattern in route_validation.go
// (BackendTLSWarnings, DirectResponsePercentWarnings).
func (s *DomainService) UpdateDomainSettings(domainID uuid.UUID, input *UpdateDomainSettingsInput) (*models.DomainSettings, []string, error) {
	// Get domain
	domain, err := s.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, nil, fmt.Errorf("domain not found: %w", err)
	}

	if err := validateDomainSettingsInput(input); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidDomainSettings, err)
	}
	if input.ExtensionPolicy != nil && inlineLua(input.ExtensionPolicy.Lua) && strictEG110(context.Background(), s.capabilities, domain.ProjectID) {
		if err := validateLuaStrict(input.ExtensionPolicy.Lua); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrInvalidDomainSettings, err)
		}
	}

	if err := s.checkRetryAfterToggle(domain, input.Headers); err != nil {
		return nil, nil, err
	}
	if err := s.checkHTTP3WithMTLS(domain, input); err != nil {
		return nil, nil, err
	}
	if err := s.checkMLDSAClientCertificates(domain, input); err != nil {
		return nil, nil, err
	}
	if err := s.checkHTTP3WithMLDSACertificate(domain, input.HTTP3); err != nil {
		return nil, nil, err
	}

	// Downloads the file, so it comes after every cheaper check.
	check, err := s.checkDynamicModule(domain, input.ExtensionPolicy)
	if err != nil {
		return nil, nil, err
	}

	// Build CTP settings config
	ctpConfig := models.DomainSettingsConfig{
		ClientConnection:  input.ClientConnection,
		Timeout:           input.Timeout,
		HTTP3:             input.HTTP3,
		TLS:               input.TLS,
		ClientIPDetection: input.ClientIPDetection,
		MTLS:              input.MTLS,
		Headers:           input.Headers,
	}

	ctx := context.Background()

	// Determine which configs are empty
	ctpEmpty := ctpConfig.IsEmpty()
	btpEmpty := input.BackendTrafficPolicy == nil || input.BackendTrafficPolicy.IsEmpty()
	extEmpty := input.ExtensionPolicy == nil || input.ExtensionPolicy.IsEmpty()

	// If ALL empty: delete all K8s resources and DB records
	if ctpEmpty && btpEmpty && extEmpty {
		ctpName := domain.K8sGatewayName + "-ctp"
		if err := s.k8sGateways.DeleteClientTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, ctpName); err != nil {
			log.Printf("Failed to delete ClientTrafficPolicy from Kubernetes: %v", err)
		}
		if err := s.settingsRepo.DeleteByDomainID(domainID); err != nil {
			log.Printf("Failed to delete domain settings from database: %v", err)
		}
		// Delete BTP
		if err := s.applyDomainBackendTrafficPolicy(ctx, domain, nil); err != nil {
			log.Printf("Failed to delete domain BTP: %v", err)
		}
		// Delete extension policy
		if err := s.applyDomainEnvoyExtensionPolicy(ctx, domain, nil); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}

	warnings := moduleWarnings(check)

	// Handle CTP independently
	if ctpEmpty {
		ctpName := domain.K8sGatewayName + "-ctp"
		if err := s.k8sGateways.DeleteClientTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, ctpName); err != nil {
			log.Printf("Failed to delete ClientTrafficPolicy from Kubernetes: %v", err)
		}
		if err := s.settingsRepo.DeleteByDomainID(domainID); err != nil {
			log.Printf("Failed to delete domain settings from database: %v", err)
		}
	} else {
		settings := &models.DomainSettings{
			DomainID:  domainID,
			ProjectID: domain.ProjectID,
			Config:    ctpConfig,
		}
		if err := s.settingsRepo.Upsert(settings); err != nil {
			return nil, nil, fmt.Errorf("failed to save domain settings: %w", err)
		}
		w, err := s.applyEnvoyGatewayClientTrafficPolicy(ctx, domain, &ctpConfig)
		if err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, w...)
	}

	// Handle BTP independently
	if err := s.applyDomainBackendTrafficPolicy(ctx, domain, input.BackendTrafficPolicy); err != nil {
		return nil, nil, err
	}

	// Handle extension policy independently
	if err := s.applyDomainEnvoyExtensionPolicy(ctx, domain, input.ExtensionPolicy); err != nil {
		return nil, nil, err
	}

	// Reload and return the settings (may be nil if CTP was empty but BTP/ext were set)
	settings, err := s.settingsRepo.GetByDomainID(domainID)
	if err != nil {
		// CTP was deleted but BTP/extension saved successfully — not an error
		return nil, warnings, nil
	}
	return settings, warnings, nil
}

// checkDynamicModule validates the dynamic module of the domain settings that
// are being saved or previewed. Its errors are ErrInvalidDomainSettings when the
// module is at fault.
func (s *DomainService) checkDynamicModule(domain *models.Domain, ext *models.EnvoyExtensionPolicyConfig) (*modulecheck.Result, error) {
	if ext == nil || ext.DynamicModule == nil {
		return nil, nil
	}
	var previous *models.DynamicModuleExtensionConfig
	policy, err := s.extPolicyRepo.GetByDomainID(domain.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("load envoy extension policy for domain %s: %w", domain.ID, err)
	}
	if err == nil {
		previous = dynamicModuleOf(policy)
	}
	result, err := s.modules.Validate(context.Background(), domain.ProjectID, domain.DomainTemplateID, ext.DynamicModule, previous)
	if errors.Is(err, ErrInvalidDynamicModule) {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDomainSettings, err)
	}
	return result, err
}

// checkRetryAfterToggle rejects newly turning off Retry-After while the
// project's cluster is older than Envoy Gateway 1.10. A domain that already
// stores it stays editable.
func (s *DomainService) checkRetryAfterToggle(domain *models.Domain, headers *models.DomainHeadersConfig) error {
	// Nothing to gate, so don't require the stored settings to be readable.
	if headers.IsEmpty() {
		return nil
	}
	stored, err := s.settingsRepo.GetByDomainID(domain.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("load domain settings for domain %s: %w", domain.ID, err)
	}
	storedSet := err == nil && stored != nil && !stored.Config.Headers.IsEmpty()
	err = checkGates(context.Background(), s.capabilities, domain.ProjectID, []gatedValue{{
		Capability: capabilities.CapRetryAfterToggle,
		Field:      "headers.disableRetryAfterHeader",
		Set:        true,
		Changed:    !storedSet,
	}})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, err)
	}
	return nil
}

// checkHTTP3WithMTLS rejects newly combining HTTP/3 with mutual TLS while the
// project's cluster is older than Envoy Gateway 1.8. A domain that already
// stores both stays editable.
func (s *DomainService) checkHTTP3WithMTLS(domain *models.Domain, input *UpdateDomainSettingsInput) error {
	if !http3WithMTLS(input.HTTP3, input.MTLS) {
		return nil
	}
	stored, err := s.settingsRepo.GetByDomainID(domain.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("load domain settings for domain %s: %w", domain.ID, err)
	}
	if err == nil && stored != nil && http3WithMTLS(stored.Config.HTTP3, stored.Config.MTLS) {
		return nil
	}
	if http3WithMTLSSupported(context.Background(), s.capabilities, domain.ProjectID) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, ErrHTTP3WithMTLSOnEG17)
}

// http3WithMTLS reports whether both HTTP/3 and mutual TLS (optional or
// required) are on.
func http3WithMTLS(http3 *models.HTTP3Config, mtls *models.DomainMTLSConfig) bool {
	return http3 != nil && http3.Enabled && mtls != nil && mtls.Enabled
}

// http3WithMTLSSupported reports whether the project's cluster can serve HTTP/3
// with mutual TLS. No capability checker means no gate, as in checkGates.
func http3WithMTLSSupported(ctx context.Context, caps l4VersionResolver, projectID uuid.UUID) bool {
	return caps == nil || caps.Has(ctx, projectID, capabilities.CapHTTP3WithClientValidation)
}

// checkHTTP3WithMLDSACertificate rejects any save with HTTP/3 on while the
// domain serves an ML-DSA managed certificate. A BYO secret that isn't a
// managed certificate's can't be checked.
func (s *DomainService) checkHTTP3WithMLDSACertificate(domain *models.Domain, http3 *models.HTTP3Config) error {
	if http3 == nil || !http3.Enabled {
		return nil
	}
	cert, err := s.servedManagedCert(domain)
	if err != nil {
		return err
	}
	if cert != nil && cert.Config.KeyAlgorithm == keyAlgorithmMLDSA {
		return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, ErrHTTP3WithMLDSA)
	}
	return nil
}

// checkMLDSAClientCertificates validates mtls.acceptMLDSAClientCertificates.
// Newly turning it on needs mutual TLS and Envoy Gateway 1.10; a domain that
// already stores it stays editable, including turning mutual TLS off. A custom
// signature algorithm list is always rejected with it, since the list would
// replace the one the flag renders.
func (s *DomainService) checkMLDSAClientCertificates(domain *models.Domain, input *UpdateDomainSettingsInput) error {
	if !acceptsMLDSAClientCertificates(input.MTLS) {
		return nil
	}
	if input.TLS != nil && len(input.TLS.SignatureAlgorithms) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, errMLDSAWithSignatureAlgorithms)
	}
	stored, err := s.settingsRepo.GetByDomainID(domain.ID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("load domain settings for domain %s: %w", domain.ID, err)
	}
	if err == nil && stored != nil && acceptsMLDSAClientCertificates(stored.Config.MTLS) {
		return nil
	}
	if !input.MTLS.Enabled {
		return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, errMLDSAWithoutMTLS)
	}
	err = checkGates(context.Background(), s.capabilities, domain.ProjectID, []gatedValue{{
		Capability: capabilities.CapMLDSACertificates,
		Field:      "ML-DSA client certificates",
		Set:        true,
		Changed:    true,
	}})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDomainSettings, err)
	}
	return nil
}

// acceptsMLDSAClientCertificates reports whether the flag is set, whether or
// not mutual TLS is on.
func acceptsMLDSAClientCertificates(mtls *models.DomainMTLSConfig) bool {
	return mtls != nil && mtls.AcceptMLDSAClientCertificates
}

// validateDomainSettingsInput checks the input alone; every error it returns is
// the caller's fault.
func validateDomainSettingsInput(input *UpdateDomainSettingsInput) error {
	// Validate CTP input
	if input.ClientConnection != nil {
		if err := input.ClientConnection.Validate(); err != nil {
			return fmt.Errorf("invalid client connection config: %w", err)
		}
	}
	if input.Timeout != nil {
		if err := input.Timeout.Validate(); err != nil {
			return fmt.Errorf("invalid timeout config: %w", err)
		}
	}
	if input.TLS != nil {
		if err := input.TLS.Validate(); err != nil {
			return fmt.Errorf("invalid TLS config: %w", err)
		}
	}
	if input.ClientIPDetection != nil {
		if err := input.ClientIPDetection.Validate(); err != nil {
			return fmt.Errorf("invalid clientIPDetection: %w", err)
		}
	}
	// ValidateShape, not Validate: Validate's "at least one CA certificate is
	// required when mTLS is enabled" rule was explicitly withdrawn for this
	// write path (mtls-warning-brief.md, Change 2) -- a client attachment can
	// supply the CA instead, via DomainService.collectCASecretRefs. Only the
	// unconditionally-correct shape checks (SAN entries, hash whitelist,
	// optional-with-matchers) run here.
	if input.MTLS != nil {
		if err := input.MTLS.ValidateShape(); err != nil {
			return fmt.Errorf("invalid mTLS config: %w", err)
		}
	}

	// Validate BTP input
	if input.BackendTrafficPolicy != nil {
		// Reject features not applicable at domain level
		if input.BackendTrafficPolicy.HealthCheck != nil {
			return errors.New("healthCheck is not supported at domain level")
		}
		if input.BackendTrafficPolicy.RateLimit != nil {
			return errors.New("rateLimit is not supported at domain level")
		}
		if input.BackendTrafficPolicy.FaultInjection != nil {
			return errors.New("faultInjection is not supported at domain level")
		}
		// Validate individual sub-configs
		if input.BackendTrafficPolicy.Retry != nil {
			if err := input.BackendTrafficPolicy.Retry.Validate(); err != nil {
				return fmt.Errorf("invalid retry config: %w", err)
			}
		}
		if input.BackendTrafficPolicy.LoadBalancer != nil {
			if err := input.BackendTrafficPolicy.LoadBalancer.Validate(); err != nil {
				return fmt.Errorf("invalid loadBalancer config: %w", err)
			}
		}
		if input.BackendTrafficPolicy.CircuitBreaker != nil {
			if err := input.BackendTrafficPolicy.CircuitBreaker.Validate(); err != nil {
				return fmt.Errorf("invalid circuitBreaker config: %w", err)
			}
		}
		if input.BackendTrafficPolicy.RequestBuffer != nil {
			if err := input.BackendTrafficPolicy.RequestBuffer.Validate(); err != nil {
				return fmt.Errorf("invalid requestBuffer config: %w", err)
			}
		}
		if len(input.BackendTrafficPolicy.ResponseOverride) > 0 {
			for i, rule := range input.BackendTrafficPolicy.ResponseOverride {
				if err := rule.Validate(); err != nil {
					return fmt.Errorf("invalid responseOverride[%d]: %w", i, err)
				}
			}
		}
		if input.BackendTrafficPolicy.Timeout != nil {
			if err := input.BackendTrafficPolicy.Timeout.Validate(); err != nil {
				return fmt.Errorf("invalid BTP timeout config: %w", err)
			}
		}
	}

	// Validate extension policy input
	if input.ExtensionPolicy != nil {
		if err := input.ExtensionPolicy.Validate(); err != nil {
			return fmt.Errorf("invalid extension policy config: %w", err)
		}
	}

	return nil
}

// mtlsNoCAWarning is Change 1's operator-facing warning (mtls-warning-brief.md):
// mTLS is enabled but the RESOLVED CA secret ref list (domain-level CACerts
// merged with active mTLS client attachments, via collectCASecretRefs) is
// empty. Computed from the resolved list rather than input.MTLS.CACerts
// alone, because a client attachment supplying the CA is a normal
// configuration that must not produce this warning -- see
// collectCASecretRefs and DomainMTLSConfig.Validate's doc comment.
//
// The consequence sentence was corrected by the Phase 2I e2e test
// (e2e/suites/domain/mtls_no_ca_test.go): the original text asserted the
// domain "will reject client connections," an untested claim about Envoy
// Gateway's runtime behavior. CI has since run that test against Envoy
// Gateway 1.8.4 and observed the opposite of a rejected handshake -- the
// gateway completes TLS and returns HTTP 500 for the life of the window.
// The security property still holds (unauthenticated traffic never reaches
// the backend), so only the described mechanism changed, not the warning's
// purpose. The Gateway-wide blast radius sentence is an inference, not a
// measurement: ClientTrafficPolicy attaches to the Gateway, not the route,
// so it necessarily affects every route behind it, but the e2e test only
// ever exercised one route, so this is worded as "likely affects" rather
// than as an observed fact.
const mtlsNoCAWarning = "mTLS is enabled but no CA certificates are available for this domain (none configured directly, and no active mTLS clients attached). The effect depends on the Envoy Gateway version. On 1.8.0 and later the gateway fails closed: requests get an HTTP 500 at the gateway (not a rejected TLS handshake) until a CA is added or an mTLS client is attached. On versions before 1.8.0 the ClientTrafficPolicy is not reconciled and the domain keeps serving traffic with NO client authentication -- it fails OPEN, so do not rely on mTLS on those versions until a CA is added or an mTLS client is attached. Because ClientTrafficPolicy is Gateway-scoped, this likely affects every route behind this domain's Gateway, not only this domain's routes."

// http3MTLSWarning tells the operator that a domain storing both HTTP/3 and
// mutual TLS is not served over HTTP/3.
const http3MTLSWarning = "HTTP/3 is off for this domain while mutual TLS is on: Envoy Gateway serves it over HTTP/1.1 and HTTP/2 only, and clients still need a certificate."

// applyEnvoyGatewayClientTrafficPolicy translates domain settings to Envoy
// Gateway ClientTrafficPolicy CRD.
//
// The returned []string carries operator-facing warnings about the policy
// just applied (mtlsNoCAWarning, http3MTLSWarning); it is nil on any error path
// and whenever there is nothing to warn about.
func (s *DomainService) applyEnvoyGatewayClientTrafficPolicy(ctx context.Context, domain *models.Domain, config *models.DomainSettingsConfig) ([]string, error) {
	caSecretRefs, err := s.collectCASecretRefs(domain, config)
	if err != nil {
		return nil, fmt.Errorf("collect CA secret refs for domain %s: %w", domain.ID, err)
	}
	ctpConfig := domainplan.BuildClientTrafficPolicyConfig(domain, config, caSecretRefs)

	if err := s.k8sGateways.CreateClientTrafficPolicy(ctx, domain.ProjectID, ctpConfig); err != nil {
		return nil, fmt.Errorf("failed to apply ClientTrafficPolicy to Kubernetes: %w", err)
	}

	var warnings []string
	if config.MTLS != nil && config.MTLS.Enabled && len(caSecretRefs) == 0 {
		warnings = append(warnings, mtlsNoCAWarning)
	}
	if http3WithMTLS(config.HTTP3, config.MTLS) {
		warnings = append(warnings, http3MTLSWarning)
	}
	return warnings, nil
}

// GetDomainBackendTrafficPolicy returns the domain-level BackendTrafficPolicy
// record for a domain, or a not-found error if the domain has none.
//
// Phase 2F Task 4: DomainHandler.GetDomainSettings read this straight off
// repository.BackendTrafficPolicyRepositoryInterface. The repository owns the
// row; the handler should not. The caller's existing shape -- treat any error
// as "no policy to report" -- is unchanged, so the error is returned rather
// than swallowed here.
func (s *DomainService) GetDomainBackendTrafficPolicy(domainID uuid.UUID) (*models.BackendTrafficPolicy, error) {
	return s.btpRepo.GetByDomainID(domainID)
}

// GetDomainEnvoyExtensionPolicy returns the domain-level EnvoyExtensionPolicy
// record for a domain, or a not-found error if the domain has none. The
// companion of GetDomainBackendTrafficPolicy; see its comment.
func (s *DomainService) GetDomainEnvoyExtensionPolicy(domainID uuid.UUID) (*models.EnvoyExtensionPolicy, error) {
	policy, err := s.extPolicyRepo.GetByDomainID(domainID)
	if err != nil {
		return nil, err
	}
	if module := dynamicModuleOf(policy); module != nil {
		if domain, err := s.domainRepo.GetByID(domainID); err == nil && domain != nil {
			policy.DynamicModuleStopped = s.modules.Stopped(domain.DomainTemplateID, module)
		}
	}
	return policy, nil
}

// RoutesWithOwnExtensions returns the domain's routes that have an extension or
// a WAF of their own. Envoy Gateway doesn't run the domain's extensions on
// those.
func (s *DomainService) RoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error) {
	return s.modules.RoutesWithOwnExtensions(domainID)
}
