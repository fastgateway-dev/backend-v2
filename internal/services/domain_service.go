// DomainService: construction and domain CRUD.
//
// This file holds the service struct, its dependency set and constructor, the
// create/read/update/delete lifecycle of a domain, and the namespace/TLS-secret
// discovery endpoints that back the create form. Settings, mTLS CA management,
// cluster application of the domain-level policies, and YAML/preview generation
// live in domain_settings.go, domain_mtls.go, domain_deploy.go and
// domain_yaml.go respectively. Phase 2F Task 3.

package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/ai"
	"github.com/fastgateway-dev/backend-v2/internal/cleanup"
	"github.com/fastgateway-dev/backend-v2/internal/cluster"
	"github.com/fastgateway-dev/backend-v2/internal/domainplan"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// DomainService handles domain business logic
type DomainService struct {
	modules              ModuleManager
	domainRepo           repository.DomainRepositoryInterface
	projectRepo          repository.ProjectRepositoryInterface
	domainTemplateRepo   repository.DomainTemplateRepositoryInterface
	k8sGateways          GatewayApplier
	k8sSecrets           Secrets
	k8sBackends          BackendApplier
	k8sPolicies          TrafficPolicyApplier
	k8sRefGrants         ReferenceGrantResetter
	settingsRepo         repository.DomainSettingsRepositoryInterface
	clientAttachmentRepo repository.ClientAttachmentRepositoryInterface
	btpRepo              repository.BackendTrafficPolicyRepositoryInterface
	extPolicyRepo        repository.EnvoyExtensionPolicyRepositoryInterface
	dtService            DomainTemplateLookup
	aiService            AIReviewer
	projectNamespaceRepo repository.ProjectNamespaceRepositoryInterface
	managedCertLookup    ManagedCertReader

	// dnsRecords is an optional dependency: DNSRecordService needs the
	// in-cluster control-plane client, so it only exists when
	// services.IsRunningInCluster() is true (cmd/server/main.go). Outside a
	// cluster it stays nil and Create's best-effort DNS-enable step (and
	// Delete's best-effort DNS-teardown step) is skipped entirely. Unlike
	// every other dependency on this struct, it is not set through
	// DomainServiceDeps/NewDomainService -- DomainService is built
	// unconditionally, before the in-cluster block that constructs
	// DNSRecordService -- so it arrives later through SetDNSRecords.
	dnsRecords DNSRecordManager

	// streamPorts is wired after construction (SetStreamPorts): Create on a
	// merged template rejects an HTTP/HTTPS port that a stream L4 route already
	// holds, and fails closed (error) if it was never wired.
	streamPorts L4PortReader

	// capabilities answers whether the project's cluster accepts
	// version-gated values (see checkGates). Wired after construction via
	// SetCapabilities; nil skips the check.
	capabilities l4VersionResolver
}

// DNSRecordManager is the slice of DNSRecordService that DomainService
// needs: enabling a managed DNS record for a domain at Create, and tearing
// one down at Delete. *DNSRecordService satisfies it structurally.
//
// Delete must be included here: the domain's DNS record is not cleaned up
// by anything else. Deleting the domain cascades its DomainDNSRecord row
// away in the database, but the live provider record it was reconciled to
// would otherwise be orphaned forever.
type DNSRecordManager interface {
	Enable(domainID, projectID, createdBy uuid.UUID, in DNSRecordInput) (*models.DomainDNSRecord, error)
	Delete(domainID, projectID uuid.UUID) error
	// CheckCollision is the create-time pre-flight: excludeDomainID is uuid.Nil
	// at create (no domain yet).
	CheckCollision(hostname string, hostedZoneID, excludeDomainID uuid.UUID) error
}

// DomainTemplateLookup is the only thing DomainService needs from
// DomainTemplateService: resolving a domain's template so its annotations can
// be copied onto the generated Gateway. *DomainTemplateService satisfies it
// structurally.
type DomainTemplateLookup interface {
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
}

// ManagedCertReader is the only thing DomainService needs from the managed
// certificate repository: reading a certificate by ID to validate an
// AttachCertificate call (it must exist, belong to the caller's project, be
// a server-usage certificate, and be ready). repository.
// ManagedCertificateRepositoryInterface satisfies it structurally.
type ManagedCertReader interface {
	GetByID(id uuid.UUID) (*models.ManagedCertificate, error)
}

// AIReviewer is the only thing DomainService needs from AIService.
//
// It is a required dependency, not an optional one: NewAIService always
// returns a usable service, and "no AI provider configured" is reported by
// IsEnabled returning false -- which every call site already checks. The
// pre-2E "s.aiService != nil" half of those conditions was a wiring guard,
// never a feature flag. *AIService satisfies this interface structurally.
type AIReviewer interface {
	IsEnabled() bool
	Review(ctx context.Context, userID uuid.UUID, req ai.ReviewRequest) (*ai.ReviewResult, error)
}

// DomainServiceDeps carries everything DomainService needs. Every field is
// required unless its comment says otherwise: before Phase 2E five of these
// arrived through setters, and eight nil-guards existed across this file to
// tolerate the ones that might not have been called.
type DomainServiceDeps struct {
	// Modules keeps the gateway template's dynamic modules in step with the
	// domain's policy.
	Modules ModuleManager

	DomainRepo         repository.DomainRepositoryInterface
	ProjectRepo        repository.ProjectRepositoryInterface
	DomainTemplateRepo repository.DomainTemplateRepositoryInterface

	// The five cluster roles this service uses. Before Phase 2E Task 7 they
	// were a single K8sService field naming all 58 methods of the cluster
	// client, of which DomainService calls fifteen.
	K8sGateways          GatewayApplier
	K8sSecrets           Secrets
	K8sBackends          BackendApplier
	K8sPolicies          TrafficPolicyApplier
	K8sRefGrants         ReferenceGrantResetter
	SettingsRepo         repository.DomainSettingsRepositoryInterface
	ClientAttachmentRepo repository.ClientAttachmentRepositoryInterface
	BtpRepo              repository.BackendTrafficPolicyRepositoryInterface
	ExtPolicyRepo        repository.EnvoyExtensionPolicyRepositoryInterface
	ProjectNamespaceRepo repository.ProjectNamespaceRepositoryInterface

	// DtService resolves a domain's template. See DomainTemplateLookup.
	DtService DomainTemplateLookup

	// AiService performs optional AI review of a proposed change. Required:
	// whether AI is actually available is AIReviewer.IsEnabled's answer, not
	// this field's nil-ness. See AIReviewer.
	AiService AIReviewer

	// ManagedCertLookup resolves a managed certificate by ID for
	// AttachCertificate's validation. See ManagedCertReader.
	ManagedCertLookup ManagedCertReader
}

// NewDomainService builds a fully-wired DomainService. It panics if a
// required dependency is missing: before Phase 2E these arrived through
// setters after construction, so a forgotten wiring line degraded silently
// at runtime instead of failing at start-up. Master design section 6.6.
func NewDomainService(deps DomainServiceDeps) *DomainService {
	var missing []string
	if deps.Modules == nil {
		missing = append(missing, "Modules")
	}
	if deps.DomainRepo == nil {
		missing = append(missing, "DomainRepo")
	}
	if deps.ProjectRepo == nil {
		missing = append(missing, "ProjectRepo")
	}
	if deps.DomainTemplateRepo == nil {
		missing = append(missing, "DomainTemplateRepo")
	}
	if deps.K8sGateways == nil {
		missing = append(missing, "K8sGateways")
	}
	if deps.K8sSecrets == nil {
		missing = append(missing, "K8sSecrets")
	}
	if deps.K8sBackends == nil {
		missing = append(missing, "K8sBackends")
	}
	if deps.K8sPolicies == nil {
		missing = append(missing, "K8sPolicies")
	}
	if deps.K8sRefGrants == nil {
		missing = append(missing, "K8sRefGrants")
	}
	if deps.SettingsRepo == nil {
		missing = append(missing, "SettingsRepo")
	}
	if deps.ClientAttachmentRepo == nil {
		missing = append(missing, "ClientAttachmentRepo")
	}
	if deps.BtpRepo == nil {
		missing = append(missing, "BtpRepo")
	}
	if deps.ExtPolicyRepo == nil {
		missing = append(missing, "ExtPolicyRepo")
	}
	if deps.ProjectNamespaceRepo == nil {
		missing = append(missing, "ProjectNamespaceRepo")
	}
	if deps.DtService == nil {
		missing = append(missing, "DtService")
	}
	if deps.AiService == nil {
		missing = append(missing, "AiService")
	}
	if deps.ManagedCertLookup == nil {
		missing = append(missing, "ManagedCertLookup")
	}
	if len(missing) > 0 {
		panic("services.NewDomainService: missing required dependency: " + strings.Join(missing, ", "))
	}

	return &DomainService{
		modules:              deps.Modules,
		domainRepo:           deps.DomainRepo,
		projectRepo:          deps.ProjectRepo,
		domainTemplateRepo:   deps.DomainTemplateRepo,
		k8sGateways:          deps.K8sGateways,
		k8sSecrets:           deps.K8sSecrets,
		k8sBackends:          deps.K8sBackends,
		k8sPolicies:          deps.K8sPolicies,
		k8sRefGrants:         deps.K8sRefGrants,
		settingsRepo:         deps.SettingsRepo,
		clientAttachmentRepo: deps.ClientAttachmentRepo,
		btpRepo:              deps.BtpRepo,
		extPolicyRepo:        deps.ExtPolicyRepo,
		projectNamespaceRepo: deps.ProjectNamespaceRepo,
		dtService:            deps.DtService,
		aiService:            deps.AiService,
		managedCertLookup:    deps.ManagedCertLookup,
	}
}

// SetDNSRecords wires the optional DNSRecordService dependency after
// construction. See the dnsRecords field comment: DomainService is built
// unconditionally in cmd/server/main.go, before the in-cluster block that
// constructs DNSRecordService, so this cannot go through DomainServiceDeps.
// Called at most once, from main.go, only when running in-cluster; never
// called means Create's DNS-enable step is a no-op.
func (s *DomainService) SetDNSRecords(r DNSRecordManager) {
	s.dnsRecords = r
}

// SetStreamPorts wires the stream L4 port reader used to keep a merged
// template's domain ports clear of stream listener ports. Called from
// main.go; without it, creating a domain on a merged template fails closed.
func (s *DomainService) SetStreamPorts(r L4PortReader) {
	s.streamPorts = r
}

// SetCapabilities wires the capability resolver that gates version-specific
// domain settings. Called from main.go.
func (s *DomainService) SetCapabilities(c l4VersionResolver) {
	s.capabilities = c
}

// ErrDomainNotFound is returned by DomainService methods that scope a
// domain lookup to a project (AttachCertificate, DetachCertificate) when the
// domain does not exist or exists but belongs to a different project. The
// two cases are deliberately indistinguishable to callers -- mirroring
// ErrTopologyNotFound (topology_service.go) -- so a cross-project lookup
// leaks no information about domains owned by another project; the handler
// maps this to 404.
var ErrDomainNotFound = errors.New("domain not found")

// ErrCertificateNotFound is returned by AttachCertificate when the managed
// certificate does not exist or belongs to a different project than the
// domain being attached to. Matches the cross-project-is-404 pattern already
// used by the managed-certificate handler (internal/handlers/
// managed_certificate_handler.go).
var ErrCertificateNotFound = errors.New("certificate not found")

// ErrCertificateWrongUsage is returned by AttachCertificate when the
// certificate's Usage is not models.ManagedCertUsageServer. Only a
// server-usage certificate can terminate a domain's Gateway listener.
var ErrCertificateWrongUsage = errors.New("certificate usage must be server")

// ErrGatewayApply wraps a failure to apply Gateway changes to the cluster
// (as opposed to input/validation errors). Handlers map it to 500, since it
// is a server-side/infra failure the client may retry unchanged.
var ErrGatewayApply = errors.New("failed to apply gateway changes")

// ErrCertificateNotReady is returned by AttachCertificate when the
// certificate's Status is not models.ManagedCertStatusReady. The Phase-3a
// distribution controller has not (yet, or successfully) pushed a leaf
// secret for it, so pointing the Gateway listener at it now would reference
// a secret that does not exist.
var ErrCertificateNotReady = errors.New("certificate is not ready")

// ErrHTTP3WithMLDSA rejects HTTP/3 on a domain serving an ML-DSA certificate:
// Envoy's QUIC listener fails on the certificate, and TLS over TCP stops being
// served with it.
var ErrHTTP3WithMLDSA = errors.New("HTTP/3 doesn't support ML-DSA server certificates: Envoy's QUIC listener accepts only RSA and ECDSA certificates.")

// ErrNoBoundListener is returned when a domain binds no listeners.
var ErrNoBoundListener = errors.New("a domain must bind at least one template listener")

// ErrUnknownBoundListener is returned when a bound listener name does not match
// a hostname-routed (HTTP/HTTPS/TLS) listener on the domain's template.
var ErrUnknownBoundListener = errors.New("bound listener is not a hostname-routed listener of the template")

// ValidateBoundListeners checks that names is non-empty and that every name
// matches a hostname-routed listener on the template. TCP/UDP listeners are
// port-routed (streams) and cannot be bound to a domain.
func ValidateBoundListeners(tmpl *models.DomainTemplate, names []string) error {
	if len(names) == 0 {
		return ErrNoBoundListener
	}
	hostname := make(map[string]struct{})
	for _, l := range tmpl.Listeners.HostnameRouted() {
		hostname[l.Name] = struct{}{}
	}
	for _, n := range names {
		if _, ok := hostname[n]; !ok {
			return fmt.Errorf("%w: %q", ErrUnknownBoundListener, n)
		}
	}
	return nil
}

// boundListeners returns the template's hostname-routed listeners matching
// names, in the template's order.
func boundListeners(tmpl *models.DomainTemplate, names []string) []models.TemplateListener {
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	var out []models.TemplateListener
	for _, l := range tmpl.Listeners.HostnameRouted() {
		if _, ok := want[l.Name]; ok {
			out = append(out, l)
		}
	}
	return out
}

// boundListenerPorts returns the ports of the bound listeners.
func boundListenerPorts(tmpl *models.DomainTemplate, names []string) []int {
	var ports []int
	for _, l := range boundListeners(tmpl, names) {
		ports = append(ports, l.Port)
	}
	return ports
}

// domainNeedsTLSSecret reports whether any bound listener terminates TLS
// (HTTPS Terminate), which requires the domain to supply a TLS secret.
func domainNeedsTLSSecret(tmpl *models.DomainTemplate, names []string) bool {
	for _, l := range boundListeners(tmpl, names) {
		if l.Protocol == models.ListenerHTTPS && l.TLSMode != models.TLSListenerPassthrough {
			return true
		}
	}
	return false
}

// CreateDomainInput represents input for creating a domain
type CreateDomainInput struct {
	Name               string        `json:"name" binding:"required"`
	Hostname           string        `json:"hostname" binding:"required"`
	DomainTemplateID   string        `json:"domainTemplateId" binding:"required"`
	TLSSecretName      string        `json:"tlsSecretName"`
	TLSSecretNamespace string        `json:"tlsSecretNamespace"`
	Namespace          string        `json:"namespace"`
	Labels             models.Labels `json:"labels,omitempty"`

	// BoundListeners names the template's hostname-routed listeners
	// (HTTP/HTTPS/TLS) this domain's Gateway exposes. At least one is required
	// and each must exist on the chosen template.
	BoundListeners []string `json:"boundListeners" binding:"required"`

	// DNS optionally enables a managed DNS record for this domain right
	// after its Gateway is created. Best-effort: see the DNS-enable step at
	// the end of Create.
	DNS *DomainDNSInput `json:"dns,omitempty"`
}

// DomainDNSInput is the opt-in DNS block on CreateDomainInput. It mirrors
// DNSRecordInput's fields in wire-friendly form (a string hosted zone ID
// instead of *uuid.UUID), since Create parses it the same way a dedicated
// DNS-record handler would.
type DomainDNSInput struct {
	Enabled      bool   `json:"enabled"`
	HostedZoneID string `json:"hostedZoneId"`
	RecordType   string `json:"recordType"`
	TTL          *int   `json:"ttl"`
	Proxied      bool   `json:"proxied"`
}

// UpdateDomainInput represents input for updating a domain
type UpdateDomainInput struct {
	Name               string        `json:"name"`
	TLSSecretName      string        `json:"tlsSecretName"`
	TLSSecretNamespace string        `json:"tlsSecretNamespace"`
	Labels             models.Labels `json:"labels,omitempty"`
}

// ListTLSSecretsResponse is the API response for listing TLS secrets
type ListTLSSecretsResponse struct {
	Namespace           string                  `json:"namespace"`
	Secrets             []cluster.TLSSecretInfo `json:"secrets"`
	AvailableNamespaces []string                `json:"availableNamespaces"`
}

// Create creates a new domain
func (s *DomainService) Create(projectID uuid.UUID, input *CreateDomainInput, createdBy uuid.UUID) (*models.Domain, error) {
	// DNS collision pre-flight: when DNS is requested, reject the whole create
	// up-front (nothing persisted, no Gateway) if the hostname's DNS is already
	// claimed inside FastGateway (another project) or by a foreign provider
	// record. Skipped out-of-cluster (dnsRecords nil), like the DNS-enable tail.
	if input.DNS != nil && input.DNS.Enabled && s.dnsRecords != nil {
		if input.DNS.HostedZoneID == "" {
			return nil, ErrNoHostedZone
		}
		zoneID, err := uuid.Parse(input.DNS.HostedZoneID)
		if err != nil {
			return nil, errors.New("invalid hostedZoneId")
		}
		if err := s.dnsRecords.CheckCollision(input.Hostname, zoneID, uuid.Nil); err != nil {
			return nil, err
		}
	}

	// Check if hostname already exists in project
	exists, err := s.domainRepo.ExistsByHostname(projectID, input.Hostname)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errors.New("hostname already exists in this project")
	}

	// Parse domain template ID
	domainTemplateID, err := uuid.Parse(input.DomainTemplateID)
	if err != nil {
		return nil, errors.New("invalid domain template ID")
	}

	// Get domain template and validate it's active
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

	// On a merged template the domain's HTTP/HTTPS ports share one Gateway with
	// every stream: reject a port a stream on the template has claimed. (Update
	// cannot change ports - they are inherited from the template - so this is
	// the only domain-side check needed.)
	if err := ValidateBoundListeners(dt, input.BoundListeners); err != nil {
		return nil, err
	}
	if err := checkDomainPortsAgainstStreams(s.streamPorts, dt, boundListenerPorts(dt, input.BoundListeners)); err != nil {
		return nil, err
	}

	// A TLS secret is required when a bound listener terminates TLS.
	if domainNeedsTLSSecret(dt, input.BoundListeners) && input.TLSSecretName == "" {
		return nil, errors.New("TLS secret name is required when a bound listener terminates TLS")
	}

	// Validate TLS secret namespace is managed by the project
	if input.TLSSecretNamespace != "" && input.TLSSecretNamespace != kubernetes.FastGatewayNamespace {
		managed, err := s.projectNamespaceRepo.ExistsByProjectAndNamespace(projectID, input.TLSSecretNamespace)
		if err != nil {
			return nil, fmt.Errorf("failed to validate TLS secret namespace: %w", err)
		}
		if !managed {
			return nil, fmt.Errorf("namespace '%s' is not managed by this project. Add it in Project Settings > Namespaces", input.TLSSecretNamespace)
		}
	}

	// Validate labels
	if input.Labels != nil {
		if err := models.ValidateLabels(input.Labels); err != nil {
			return nil, err
		}
	}

	// Default and validate domain namespace
	if input.Namespace == "" {
		input.Namespace = kubernetes.FastGatewayNamespace
	}
	if input.Namespace != kubernetes.FastGatewayNamespace {
		ns, err := s.projectNamespaceRepo.GetByProjectAndNamespace(projectID, input.Namespace)
		if err != nil {
			return nil, fmt.Errorf("namespace '%s' is not registered for this project", input.Namespace)
		}
		if !ns.HasCapability(models.NamespaceCapabilityDeployGateway) {
			return nil, fmt.Errorf("namespace '%s' is not enabled for deployment (missing capability '%s')", input.Namespace, models.NamespaceCapabilityDeployGateway)
		}
	}

	// Generate K8s resource names
	k8sGatewayName := generateK8sName(input.Hostname)

	// Inherit settings from domain template
	k8sGatewayClass := dt.K8sGatewayClassName

	domain := &models.Domain{
		ProjectID:          projectID,
		DomainTemplateID:   &domainTemplateID,
		Name:               input.Name,
		Hostname:           input.Hostname,
		BoundListeners:     input.BoundListeners,
		Namespace:          input.Namespace,
		TLSSecretName:      input.TLSSecretName,
		TLSSecretNamespace: input.TLSSecretNamespace,
		K8sGatewayName:     k8sGatewayName,
		K8sGatewayClass:    k8sGatewayClass,
		Status:             models.DomainStatusPending,
		CreatedBy:          createdBy,
		Labels:             input.Labels,
	}
	// Selecting a managed certificate's secret as the domain's TLS attaches
	// that certificate as a first-class relationship (so its in-use delete
	// guard applies). A plain BYO secret leaves this nil.
	domain.ManagedCertificateID = s.inferManagedCert(projectID, input.TLSSecretName)

	if err := s.domainRepo.Create(domain); err != nil {
		return nil, err
	}

	// Create Gateway in Kubernetes
	ctx := context.Background()
	gatewayConfig := domainplan.BuildGatewayConfig(domain, dt, dt.Annotations)

	if err := s.k8sGateways.CreateGateway(ctx, projectID, gatewayConfig); err != nil {
		log.Printf("Failed to create Gateway in Kubernetes: %v", err)
		domain.Status = models.DomainStatusError
		domain.StatusMessage = fmt.Sprintf("Failed to create Gateway: %v", err)
		_ = s.domainRepo.Update(domain)
		return domain, nil // Return domain but with error status
	}

	// Update status to active
	domain.Status = models.DomainStatusActive
	domain.StatusMessage = "Gateway created successfully"
	_ = s.domainRepo.Update(domain)

	// Sync ReferenceGrants if domain is in a non-default namespace
	if input.Namespace != kubernetes.FastGatewayNamespace {
		s.syncReferenceGrants(projectID)
	}

	// Best-effort: enable a managed DNS record for the domain just created.
	// Opt-in (input.DNS.Enabled) and only possible when dnsRecords was wired
	// (see SetDNSRecords -- nil outside a cluster). A failure here must not
	// fail domain creation: the domain and its Gateway already exist, and
	// the DNS record can always be enabled later through the dedicated
	// endpoint.
	if input.DNS != nil && input.DNS.Enabled && s.dnsRecords != nil {
		in := DNSRecordInput{
			RecordType: models.DNSRecordType(input.DNS.RecordType),
			TTL:        input.DNS.TTL,
			Proxied:    input.DNS.Proxied,
		}
		if input.DNS.HostedZoneID != "" {
			if id, err := uuid.Parse(input.DNS.HostedZoneID); err == nil {
				in.HostedZoneID = &id
			}
		}
		if _, err := s.dnsRecords.Enable(domain.ID, domain.ProjectID, createdBy, in); err != nil {
			log.Printf("Failed to enable DNS record for domain %s: %v", domain.ID, err)
			// best-effort: the domain succeeds; the DNS record can be enabled later
		}
	}

	return domain, nil
}

// GetByID gets a domain by ID
func (s *DomainService) GetByID(id uuid.UUID) (*models.Domain, error) {
	return s.domainRepo.GetByID(id)
}

// ListByProjectID lists domains in a project
func (s *DomainService) ListByProjectID(projectID uuid.UUID, page, limit int, search string, status string, labels map[string]string) ([]models.Domain, int64, error) {
	return s.domainRepo.ListByProjectID(projectID, page, limit, search, status, labels)
}

// Update updates a domain
func (s *DomainService) Update(id uuid.UUID, input *UpdateDomainInput) (*models.Domain, error) {
	domain, err := s.domainRepo.GetByID(id)
	if err != nil {
		return nil, err
	}

	if input.Name != "" {
		domain.Name = input.Name
	}

	if input.TLSSecretName != "" {
		domain.TLSSecretName = input.TLSSecretName
		// Re-derive the managed-cert attachment from the new TLS secret:
		// selecting a managed certificate's secret attaches it; switching to a
		// BYO secret detaches it.
		domain.ManagedCertificateID = s.inferManagedCert(domain.ProjectID, input.TLSSecretName)
		if err := s.checkServedCertHTTP3(domain); err != nil {
			return nil, err
		}
	}

	if input.TLSSecretNamespace != "" {
		if input.TLSSecretNamespace != kubernetes.FastGatewayNamespace {
			managed, err := s.projectNamespaceRepo.ExistsByProjectAndNamespace(domain.ProjectID, input.TLSSecretNamespace)
			if err != nil {
				return nil, fmt.Errorf("failed to validate TLS secret namespace: %w", err)
			}
			if !managed {
				return nil, fmt.Errorf("namespace '%s' is not managed by this project. Add it in Project Settings > Namespaces", input.TLSSecretNamespace)
			}
		}
		domain.TLSSecretNamespace = input.TLSSecretNamespace
	}

	if input.Labels != nil {
		if err := models.ValidateLabels(input.Labels); err != nil {
			return nil, err
		}
		domain.Labels = input.Labels
	}

	// Note: TLS policy and port cannot be updated - they are inherited from the template

	if err := s.domainRepo.Update(domain); err != nil {
		return nil, err
	}

	if err := s.applyGateway(domain); err != nil {
		return domain, err
	}

	return domain, nil
}

// applyGateway builds the Gateway config for domain's current state and
// applies it to the cluster, mirroring Create's apply-and-status-handling
// path (domain_service.go:299-310 above): a failed apply sets
// DomainStatusError with a StatusMessage and persists it; a successful apply
// sets DomainStatusActive and re-syncs ReferenceGrants for the domain's
// project. It is the single place Update, AttachCertificate and
// DetachCertificate go through to push a listener change to the live
// Gateway -- before this, Update was DB-only and never touched the cluster
// (the "TODO: Update Kubernetes resources" it replaces), so a TLS secret or
// managed-certificate change never actually reached Envoy Gateway.
func (s *DomainService) applyGateway(domain *models.Domain) error {
	ctx := context.Background()

	// Fail closed: never overwrite a live Gateway with an empty-listener config
	// because the domain's template could not be resolved (deleted / transient
	// error). Doing so would drop all traffic for the hostname -- the exact
	// invariant this feature must not break.
	gatewayConfig, err := s.gatewayConfigForApply(domain)
	if err != nil {
		log.Printf("Refusing to apply Gateway for domain %s: %v", domain.ID, err)
		domain.Status = models.DomainStatusError
		domain.StatusMessage = fmt.Sprintf("Failed to update Gateway: %v", err)
		_ = s.domainRepo.Update(domain)
		return fmt.Errorf("%w: %v", ErrGatewayApply, err)
	}

	if err := s.k8sGateways.UpdateGateway(ctx, domain.ProjectID, gatewayConfig); err != nil {
		log.Printf("Failed to update Gateway in Kubernetes: %v", err)
		domain.Status = models.DomainStatusError
		domain.StatusMessage = fmt.Sprintf("Failed to update Gateway: %v", err)
		_ = s.domainRepo.Update(domain)
		return fmt.Errorf("%w: %v", ErrGatewayApply, err)
	}

	domain.Status = models.DomainStatusActive
	domain.StatusMessage = "Gateway updated successfully"
	_ = s.domainRepo.Update(domain)

	// Reconcile ReferenceGrants for the domain's project. Safe to call on
	// every apply: syncReferenceGrants recomputes the full set of grants a
	// project needs from scratch, so a no-op project (single domain in
	// fastgateway-system, no extra namespaces) just re-applies the same
	// no-op state.
	s.syncReferenceGrants(domain.ProjectID)

	return nil
}

// inferManagedCert returns the managed certificate a domain should be
// attached to when its TLS secret IS a FastGateway managed server
// certificate's secret -- named "cert-<certID>", ready, and in this project.
// It returns nil for an empty name, a plain BYO secret, or a name that does
// not resolve to a ready server certificate, so the domain stays on the BYO
// TLSSecretName path. This lets selecting a managed certificate as a domain's
// TLS at create/update transparently become a first-class attachment (so the
// certificate's in-use delete guard applies) without a separate attach step.
func (s *DomainService) inferManagedCert(projectID uuid.UUID, tlsSecretName string) *uuid.UUID {
	certID, ok := managedCertIDFromSecretName(tlsSecretName)
	if !ok {
		return nil
	}
	cert, err := s.managedCertLookup.GetByID(certID)
	if err != nil {
		return nil
	}
	if cert.ProjectID != projectID ||
		cert.Usage != models.ManagedCertUsageServer ||
		cert.Status != models.ManagedCertStatusReady {
		return nil
	}
	return &certID
}

// managedCertIDFromSecretName parses a managed certificate's secret name,
// "cert-<certID>".
func managedCertIDFromSecretName(name string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(name, "cert-")
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest)
	return id, err == nil
}

// AttachCertificate points domain at a managed certificate and re-applies
// its Gateway listener. It does NOT distribute the certificate's secret --
// the Phase-3a distribution controller already pushes every ready
// certificate's leaf to cert-<id> in fastgateway-system, and
// domainplan.BuildGatewayConfig resolves the listener to that deterministic
// name whenever a domain carries a ManagedCertificateID, so attaching here
// only needs to set the foreign key and re-apply.
func (s *DomainService) AttachCertificate(domainID, certID, projectID uuid.UUID) (*models.Domain, error) {
	domain, err := s.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, fmt.Errorf("get domain: %w", ErrDomainNotFound)
	}
	if domain.ProjectID != projectID {
		return nil, ErrDomainNotFound
	}

	cert, err := s.managedCertLookup.GetByID(certID)
	if err != nil {
		return nil, fmt.Errorf("get certificate: %w", ErrCertificateNotFound)
	}
	if cert.ProjectID != projectID {
		return nil, ErrCertificateNotFound
	}
	if cert.Usage != models.ManagedCertUsageServer {
		return nil, ErrCertificateWrongUsage
	}
	if cert.Status != models.ManagedCertStatusReady {
		return nil, ErrCertificateNotReady
	}
	if err := s.checkStoredHTTP3WithCert(domain.ID, cert); err != nil {
		return nil, err
	}

	domain.ManagedCertificateID = &certID
	if err := s.domainRepo.Update(domain); err != nil {
		return nil, err
	}

	if err := s.applyGateway(domain); err != nil {
		return domain, err
	}

	return domain, nil
}

// servedManagedCert returns the managed certificate domain's Gateway serves:
// the attached one, otherwise the one whose secret TLSSecretName names, in the
// same project and whatever its status (its old secret can outlive a failed
// renewal). It returns nil for a BYO secret.
func (s *DomainService) servedManagedCert(domain *models.Domain) (*models.ManagedCertificate, error) {
	attached := domain.ManagedCertificateID != nil
	var certID uuid.UUID
	if attached {
		certID = *domain.ManagedCertificateID
	} else {
		id, ok := managedCertIDFromSecretName(domain.TLSSecretName)
		if !ok {
			return nil, nil
		}
		certID = id
	}
	cert, err := s.managedCertLookup.GetByID(certID)
	if !attached && errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load certificate for domain %s: %w", domain.ID, err)
	}
	if !attached && cert.ProjectID != domain.ProjectID {
		return nil, nil
	}
	return cert, nil
}

// checkServedCertHTTP3 rejects a change that would make domain serve an ML-DSA
// certificate while its stored settings have HTTP/3 on.
func (s *DomainService) checkServedCertHTTP3(domain *models.Domain) error {
	cert, err := s.servedManagedCert(domain)
	if err != nil || cert == nil {
		return err
	}
	return s.checkStoredHTTP3WithCert(domain.ID, cert)
}

// checkStoredHTTP3WithCert rejects serving cert on a domain whose stored
// settings have HTTP/3 on, if cert is ML-DSA.
func (s *DomainService) checkStoredHTTP3WithCert(domainID uuid.UUID, cert *models.ManagedCertificate) error {
	if cert.Config.KeyAlgorithm != keyAlgorithmMLDSA {
		return nil
	}
	stored, err := s.settingsRepo.GetByDomainID(domainID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load domain settings for domain %s: %w", domainID, err)
	}
	if stored.Config.HTTP3 != nil && stored.Config.HTTP3.Enabled {
		return ErrHTTP3WithMLDSA
	}
	return nil
}

// DetachCertificate clears domain's managed certificate FK and re-applies
// its Gateway listener. domainplan.BuildGatewayConfig sees the nil FK and
// falls back to the domain's legacy TLSSecretName/TLSSecretNamespace, so the
// listener reverts to whatever BYO secret the domain had configured.
func (s *DomainService) DetachCertificate(domainID, projectID uuid.UUID) (*models.Domain, error) {
	domain, err := s.domainRepo.GetByID(domainID)
	if err != nil {
		return nil, fmt.Errorf("get domain: %w", ErrDomainNotFound)
	}
	if domain.ProjectID != projectID {
		return nil, ErrDomainNotFound
	}

	// The listener falls back to TLSSecretName, which may name another
	// managed certificate's secret.
	fallback := *domain
	fallback.ManagedCertificateID = nil
	if err := s.checkServedCertHTTP3(&fallback); err != nil {
		return nil, err
	}

	domain.ManagedCertificateID = nil
	if err := s.domainRepo.Update(domain); err != nil {
		return nil, err
	}

	if err := s.applyGateway(domain); err != nil {
		return domain, err
	}

	return domain, nil
}

// ErrDomainHasRoutes is returned by Delete while the domain still has routes.
// Deleting the domain row cascades the route rows away, but nothing deletes
// their HTTPRoutes, policies and Backends; they would stay in the cluster and
// re-attach to any later Gateway with the same name (it is derived from the
// hostname). Routes must be deleted first, through their approval flow.
var ErrDomainHasRoutes = errors.New("domain still has routes; delete its routes first")

// Delete deletes a domain: its cluster objects and DNS record first, then its
// rows. Any cleanup failure keeps every row and returns ErrClusterCleanup, so
// the delete can be retried; removing the rows first would forget objects
// that are still deployed (a Gateway that keeps serving, a DNS record that
// keeps pointing at its address). Every step treats "already gone" as done.
func (s *DomainService) Delete(id uuid.UUID) error {
	domain, err := s.domainRepo.GetByID(id)
	if err != nil {
		return err
	}

	routes, err := s.domainRepo.CountRoutes(id)
	if err != nil {
		return fmt.Errorf("count domain routes: %w", err)
	}
	if routes > 0 {
		return ErrDomainHasRoutes
	}

	ctx := context.Background()
	var steps cleanup.Errors

	// DNS goes first, and its failure stops the delete before the Gateway:
	// once the Gateway is gone its load-balancer address can be handed to
	// someone else, and a record still pointing at it would send this
	// hostname's traffic there. Only possible when dnsRecords was wired (see
	// SetDNSRecords -- nil outside a cluster).
	if s.dnsRecords != nil {
		if err := s.dnsRecords.Delete(id, domain.ProjectID); err != nil {
			log.Printf("Failed to delete DNS record for domain %s: %v", id, err)
			return cleanup.Wrap(fmt.Errorf("DNS record: %w", err))
		}
	}

	// The Gateway goes before the domain-level policies attached to it, so a
	// failure never leaves it serving without them.
	if err := s.k8sGateways.DeleteGateway(ctx, domain.ProjectID, domain.Namespace, domain.K8sGatewayName); err != nil {
		log.Printf("Failed to delete Gateway from Kubernetes: %v", err)
		steps.Add("Gateway", err)
	} else {
		ctpName := domain.K8sGatewayName + "-ctp"
		steps.Add("ClientTrafficPolicy", s.k8sGateways.DeleteClientTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, ctpName))

		eepName := domain.K8sGatewayName + "-eep"
		steps.Add("EnvoyExtensionPolicy", s.modules.Deploy(ctx, domain.DomainTemplateID, models.ModuleOwner{DomainID: &domain.ID}, nil, func(bool) error {
			return s.k8sPolicies.DeleteEnvoyExtensionPolicy(ctx, domain.ProjectID, domain.Namespace, eepName)
		}))
		extProcBackendName := kubernetes.GenerateExtProcBackendNameForDomain(domain.K8sGatewayName)
		steps.Add("ext-proc Backend", s.k8sBackends.DeleteBackend(ctx, domain.ProjectID, domain.Namespace, extProcBackendName))

		btpName := domain.K8sGatewayName + "-btp"
		steps.Add("BackendTrafficPolicy", s.k8sPolicies.DeleteBackendTrafficPolicy(ctx, domain.ProjectID, domain.Namespace, btpName))

		// mTLS CA Secrets the domain uploaded; only its settings row knows
		// their names.
		settings, err := s.settingsRepo.GetByDomainID(id)
		switch {
		case err == nil && settings.Config.MTLS != nil:
			for _, ca := range settings.Config.MTLS.CACerts {
				steps.Add("mTLS CA Secret "+ca.SecretName, s.k8sSecrets.DeleteSecret(ctx, domain.ProjectID, domain.Namespace, ca.SecretName))
			}
		case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
			// Unread settings are not "no CA Secrets".
			steps.Add("read domain settings", err)
		}
	}

	if err := steps.Err(); err != nil {
		log.Printf("Domain %s delete kept its rows: %v", id, err)
		return err
	}

	// Everything deployed is gone; the rows may follow. These cascade with
	// the domain row too, but are removed explicitly as before.
	_ = s.btpRepo.DeleteByDomainID(id)
	_ = s.extPolicyRepo.DeleteByDomainID(id)
	_ = s.settingsRepo.DeleteByDomainID(id)

	projectID := domain.ProjectID
	domainNamespace := domain.Namespace

	if err := s.domainRepo.Delete(id); err != nil {
		return err
	}

	// After DB deletion, sync ReferenceGrants to potentially remove this namespace
	if domainNamespace != kubernetes.FastGatewayNamespace {
		s.syncReferenceGrants(projectID)
	}

	return nil
}

// generateK8sName generates a valid Kubernetes resource name from a hostname
func generateK8sName(hostname string) string {
	// Replace dots with dashes and ensure it's lowercase
	name := strings.ReplaceAll(hostname, ".", "-")
	name = strings.ToLower(name)

	// Ensure it starts with a letter
	if len(name) > 0 && (name[0] < 'a' || name[0] > 'z') {
		name = "gw-" + name
	}

	// Truncate to 63 characters (K8s name limit)
	if len(name) > 63 {
		name = name[:63]
	}

	return name
}

// ListTLSSecrets lists TLS secrets available for the given project and namespace
func (s *DomainService) ListTLSSecrets(ctx context.Context, projectID uuid.UUID, namespace string) (*ListTLSSecretsResponse, error) {
	// Default to fastgateway-system
	if namespace == "" {
		namespace = kubernetes.FastGatewayNamespace
	}

	// Validate namespace is either fastgateway-system or managed by the project
	if namespace != kubernetes.FastGatewayNamespace {
		managed, err := s.projectNamespaceRepo.ExistsByProjectAndNamespace(projectID, namespace)
		if err != nil {
			return nil, fmt.Errorf("failed to check namespace: %w", err)
		}
		if !managed {
			return nil, fmt.Errorf("namespace '%s' is not managed by this project", namespace)
		}
	}

	// Query K8s for TLS secrets
	secrets, err := s.k8sSecrets.ListTLSSecrets(ctx, projectID, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to list TLS secrets: %w", err)
	}

	// Build available namespaces list — only those with the tls_secret capability.
	availableNamespaces := []string{kubernetes.FastGatewayNamespace}
	projectNamespaces, err := s.projectNamespaceRepo.ListByCapability(projectID, models.NamespaceCapabilityTLSSecret)
	if err == nil {
		for _, ns := range projectNamespaces {
			if ns.Namespace != kubernetes.FastGatewayNamespace {
				availableNamespaces = append(availableNamespaces, ns.Namespace)
			}
		}
	}

	return &ListTLSSecretsResponse{
		Namespace:           namespace,
		Secrets:             secrets,
		AvailableNamespaces: availableNamespaces,
	}, nil
}

// ListAvailableNamespaces returns namespaces eligible for domain deployment.
// Sourced from project_namespaces with the deploy_gateway capability, plus
// fastgateway-system always.
func (s *DomainService) ListAvailableNamespaces(ctx context.Context, projectID uuid.UUID) ([]string, error) {
	out := []string{kubernetes.FastGatewayNamespace}
	rows, err := s.projectNamespaceRepo.ListByCapability(projectID, models.NamespaceCapabilityDeployGateway)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{kubernetes.FastGatewayNamespace: true}
	for _, r := range rows {
		if !seen[r.Namespace] {
			out = append(out, r.Namespace)
			seen[r.Namespace] = true
		}
	}
	return out, nil
}
