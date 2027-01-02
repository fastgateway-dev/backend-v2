package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/ai"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
)

// AIServiceInterface defines the public methods of AIService
type AIServiceInterface interface {
	IsEnabled() bool
	GetStatus() ai.AIStatus
	Generate(ctx context.Context, userID uuid.UUID, req ai.GenerateRequest) (<-chan ai.StreamChunk, error)
	Review(ctx context.Context, userID uuid.UUID, req ai.ReviewRequest) (*ai.ReviewResult, error)
	ReviewApproval(ctx context.Context, userID uuid.UUID, approval *models.Approval, diff *services.ApprovalDiffResult) (*ai.ReviewResult, error)
	Chat(ctx context.Context, userID uuid.UUID, req ai.ChatRequest) (<-chan ai.StreamChunk, error)
	TestAIConfig(ctx context.Context, provider, apiKey, model string, maxTokens int, baseURL string) error
}

// ApprovalServiceInterface defines the public methods of ApprovalService
type ApprovalServiceInterface interface {
	GetByID(id uuid.UUID) (*models.Approval, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, status string, entityType string) ([]models.Approval, int64, error)
	CountPendingByProjectID(projectID uuid.UUID) (int64, error)
	ApproveStage(approvalID, stageID uuid.UUID, reviewer *models.User) (*models.Approval, error)
	RejectStage(approvalID, stageID uuid.UUID, reviewer *models.User, comment string) (*models.Approval, error)
	CancelApproval(approvalID uuid.UUID, user *models.User) (*models.Approval, error)
	ListPolicies(projectID uuid.UUID) ([]models.ApprovalPolicy, error)
	UpsertPolicy(policy *models.ApprovalPolicy) error
	GetDiff(id uuid.UUID) (*services.ApprovalDiffResult, error)
	UpdateAIReview(approval *models.Approval) error
}

// AuditServiceInterface defines the public methods of AuditService
type AuditServiceInterface interface {
	LogAction(projectID *uuid.UUID, user *models.User, action string, resourceType string, resourceID *uuid.UUID, resourceName string, details models.AuditDetails, ipAddress string, userAgent string) error
	ListByProjectID(projectID uuid.UUID, page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)
	ExportByProjectID(projectID uuid.UUID, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error)
	CleanupOlderThan(projectID uuid.UUID, days int) (int64, error)
	ListSystem(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)
	ExportSystem(resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error)
	CleanupSystemOlderThan(days int) (int64, error)
}

// AuthServiceInterface defines the public methods of AuthService
type AuthServiceInterface interface {
	Login(username, password string) (*services.LoginResponse, error)
	RefreshToken(ctx context.Context, refreshToken string, h http.Header) (*services.LoginResponse, error)
	ValidateToken(tokenString string) (*models.User, error)
	ValidateAPIToken(tokenString string) (*models.User, error)
	CreateAPIToken(userID uuid.UUID, name string, expiresAt *time.Time) (*models.APIToken, string, error)
	ListAPITokens(userID uuid.UUID) ([]models.APIToken, error)
	CountAPITokens(userID uuid.UUID) (int64, error)
	RevokeAPIToken(tokenID, userID uuid.UUID) error
	ChangePassword(ctx context.Context, userID uuid.UUID, currentPassword, newPassword, refreshToken string, h http.Header) (*services.LoginResponse, error)
	RevokeSessions(userID uuid.UUID) error
	GenerateTokensForUser(user *models.User) (accessToken, refreshToken string, err error)
}

// CertificateIssuerServiceInterface defines the public methods of
// CertificateIssuerService that CertificateIssuerHandler uses.
type CertificateIssuerServiceInterface interface {
	Create(input *services.CreateIssuerInput, createdBy uuid.UUID) (*models.CertificateIssuer, error)
	List() ([]models.CertificateIssuer, error)
	GetByID(id uuid.UUID) (*models.CertificateIssuer, error)
	Delete(id uuid.UUID) error
}

// IssuerGrantServiceInterface defines the public methods of
// IssuerGrantService that IssuerGrantHandler uses.
type IssuerGrantServiceInterface interface {
	Grant(issuerID, projectID, by uuid.UUID) error
	ListGrants(issuerID uuid.UUID) ([]models.IssuerProjectGrant, error)
	Revoke(issuerID, projectID uuid.UUID) error
}

// ManagedCertificateServiceInterface defines the public methods of
// ManagedCertificateService that ManagedCertificateHandler uses.
// OnApproved, OnRejected, and OnCancelled are the approval.Completer methods
// the approval engine calls directly and are intentionally not part of this
// handler-facing slice.
type ManagedCertificateServiceInterface interface {
	Create(projectID uuid.UUID, input *services.CreateCertificateInput, createdBy uuid.UUID) (*models.ManagedCertificate, *models.Approval, error)
	GetByID(id uuid.UUID) (*models.ManagedCertificate, error)
	ListProjectCertificatesEnriched(projectID uuid.UUID, page, limit int, f repository.CertificateListFilter, viewerID uuid.UUID) ([]services.EnrichedCertificate, int64, error)
	ListFleetCertificates(page, limit int, f repository.CertificateListFilter, viewerID uuid.UUID) ([]services.EnrichedCertificate, int64, error)
	Delete(id uuid.UUID) error
	Status(id uuid.UUID) (*services.CertStatus, error)
	IssuersForProject(projectID uuid.UUID) ([]models.CertificateIssuer, error)
	DistributionStatus(certID uuid.UUID) (*models.CertificateDistribution, error)
	Resync(certID uuid.UUID) error
	RequestExport(certID, requestedBy uuid.UUID) (*models.Approval, error)
	ExportBundle(certID, userID uuid.UUID) (leafPEM, keyPEM, caChainPEM []byte, err error)
	HasUsableExportGrant(certID, userID uuid.UUID) (bool, error)
}

// ClientReader is the slice of ClientService that ClientAttachmentHandler
// uses: it resolves a client by ID so the handler can authorize the caller
// against that client's team before listing or attaching its routes. Named
// for the capability and satisfied structurally, following Task 8's
// RouteApprovalReader -- which sits in the same handler struct. The handler
// declared the 18-method ClientServiceInterface in full to call one method.
type ClientReader interface {
	GetByID(id uuid.UUID) (*models.Client, error)
}

// CommentServiceInterface defines the public methods of CommentService
type CommentServiceInterface interface {
	Create(approvalID uuid.UUID, user *models.User, body string) (*models.ApprovalComment, error)
	ListByApprovalID(approvalID uuid.UUID) ([]models.ApprovalComment, error)
	CountByApprovalID(approvalID uuid.UUID) (int64, error)
}

// DNSCredentialServiceInterface defines the public methods of
// DNSCredentialService that DNSCredentialHandler uses. DecryptedCredentials
// is service-internal (used by the issuer service in a later task) and is
// intentionally not part of this handler-facing slice.
type DNSCredentialServiceInterface interface {
	Create(input *services.CreateDNSCredentialInput, createdBy uuid.UUID) (*models.DNSProviderCredential, error)
	List() ([]models.DNSProviderCredential, error)
	GetByID(id uuid.UUID) (*models.DNSProviderCredential, error)
	Update(id uuid.UUID, input *services.UpdateDNSCredentialInput) (*models.DNSProviderCredential, error)
	Delete(id uuid.UUID) error
}

// DNSHostedZoneServiceInterface defines the public methods of
// DNSHostedZoneService that DNSHostedZoneHandler uses.
type DNSHostedZoneServiceInterface interface {
	Create(name string, credID, createdBy uuid.UUID) (*models.DNSHostedZone, error)
	List() ([]models.DNSHostedZone, error)
	GetByID(id uuid.UUID) (*models.DNSHostedZone, error)
	Delete(id uuid.UUID) error
}

// DNSRecordServiceInterface defines the public methods of DNSRecordService
// that DNSRecordHandler uses.
type DNSRecordServiceInterface interface {
	Enable(domainID, projectID, createdBy uuid.UUID, in services.DNSRecordInput) (*models.DomainDNSRecord, error)
	Get(domainID, projectID uuid.UUID) (*models.DomainDNSRecord, error)
	List(projectID uuid.UUID) ([]models.DNSRecordListItem, error)
	Update(domainID, projectID uuid.UUID, in services.DNSRecordInput) (*models.DomainDNSRecord, error)
	Delete(domainID, projectID uuid.UUID) error
	Refresh(domainID, projectID uuid.UUID) (*models.DomainDNSRecord, error)
}

// DomainReader is the slice of DomainService that AIHandler uses: it resolves
// a domain by ID to build the ai.DomainContext (id, name, hostname) that every
// generation request carries. Named for the capability and satisfied
// structurally, following Task 8's RouteApprovalReader. The handler declared
// the 14-method DomainServiceInterface in full to call one method.
type DomainReader interface {
	GetByID(id uuid.UUID) (*models.Domain, error)
}

// DomainPolicyReader is the slice of DomainService that DomainHandler uses to
// fill in the policy halves of a domain's settings response. Named for the
// capability and satisfied structurally, following Phase 2E's ClientReader and
// DomainReader.
//
// Phase 2F Task 4: the handler previously held
// repository.BackendTrafficPolicyRepositoryInterface and
// repository.EnvoyExtensionPolicyRepositoryInterface directly -- two whole
// repository interfaces reached across the service layer to call one method
// each.
type DomainPolicyReader interface {
	GetDomainBackendTrafficPolicy(domainID uuid.UUID) (*models.BackendTrafficPolicy, error)
	GetDomainEnvoyExtensionPolicy(domainID uuid.UUID) (*models.EnvoyExtensionPolicy, error)
	RoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error)
}

// DomainEntrypointServiceInterface defines the public methods of
// DomainEntrypointService
type DomainEntrypointServiceInterface interface {
	Entrypoint(ctx context.Context, projectID, domainID uuid.UUID) (*services.DomainEntrypoint, error)
}

// DomainServiceInterface defines the public methods of DomainService
type DomainServiceInterface interface {
	Create(projectID uuid.UUID, input *services.CreateDomainInput, createdBy uuid.UUID) (*models.Domain, error)
	GetByID(id uuid.UUID) (*models.Domain, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, search string, status string, labels map[string]string) ([]models.Domain, int64, error)
	Update(id uuid.UUID, input *services.UpdateDomainInput) (*models.Domain, error)
	Delete(id uuid.UUID) error
	GetDomainSettings(domainID uuid.UUID) (*models.DomainSettings, error)
	UpdateDomainSettings(domainID uuid.UUID, input *services.UpdateDomainSettingsInput) (*models.DomainSettings, []string, error)
	GenerateYAMLs(domainID uuid.UUID) (*services.DomainYAMLs, error)
	PreviewCreate(projectID uuid.UUID, input *services.DomainCreatePreviewInput, userID uuid.UUID) (*services.DomainCreatePreviewResult, error)
	PreviewSettingsChanges(domainID uuid.UUID, input *services.DomainSettingsPreviewInput, userID uuid.UUID) (*services.DomainSettingsPreviewResult, error)
	AddDomainMTLSCA(ctx context.Context, domainID uuid.UUID, input *services.AddDomainMTLSCAInput) (*models.DomainSettings, error)
	RemoveDomainMTLSCA(ctx context.Context, domainID uuid.UUID, caID string) (*models.DomainSettings, error)
	ListTLSSecrets(ctx context.Context, projectID uuid.UUID, namespace string) (*services.ListTLSSecretsResponse, error)
	ListAvailableNamespaces(ctx context.Context, projectID uuid.UUID) ([]string, error)
	AttachCertificate(domainID, certID, projectID uuid.UUID) (*models.Domain, error)
	DetachCertificate(domainID, projectID uuid.UUID) (*models.Domain, error)
}

// StreamServiceInterface defines the public methods of StreamService used by StreamHandler
type StreamServiceInterface interface {
	Create(projectID uuid.UUID, in services.CreateStreamInput, user *models.User) (*models.Stream, error)
	Get(id uuid.UUID) (*models.Stream, error)
	List(projectID uuid.UUID) ([]models.Stream, error)
	Update(id uuid.UUID, in services.UpdateStreamInput) (*models.Stream, error)
	Delete(id uuid.UUID) error
}

// StreamViewServiceInterface is the read-only stream views StreamHandler
// serves: the entry point of a stream, and of a template before a stream
// exists. *services.StreamViewService satisfies it.
type StreamViewServiceInterface interface {
	StreamEntrypoint(ctx context.Context, stream *models.Stream) (*services.StreamEntrypoint, error)
	TemplateEntrypoint(ctx context.Context, projectID, templateID uuid.UUID) (*services.StreamEntrypoint, error)
	ListWithSummary(projectID uuid.UUID) ([]services.StreamListItem, error)
}

// TemplateDomainLister is the slice of DomainTemplateService that
// DomainTemplateHandler uses to answer "which domains use this template".
// Named for the capability and satisfied structurally, following Phase 2E's
// ClientReader and DomainReader.
//
// Phase 2F Task 4: the handler previously held
// repository.DomainRepositoryInterface -- a 15-method repository interface
// reached across the service layer to call one method.
type TemplateDomainLister interface {
	ListDomainsByTemplateID(templateID uuid.UUID) ([]models.Domain, error)
}

// TemplateModuleManager is what DynamicModuleHandler needs from
// services.DynamicModules.
type TemplateModuleManager interface {
	List(templateID uuid.UUID) ([]services.TemplateModule, error)
	Stop(ctx context.Context, templateID uuid.UUID, sha256 string, by uuid.UUID) (urls []string, err error)
	Allow(ctx context.Context, templateID uuid.UUID, sha256 string) (urls []string, err error)
}

// TemplateReader reads one gateway template.
type TemplateReader interface {
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
}

// DomainTemplateServiceInterface defines the public methods of DomainTemplateService
type DomainTemplateServiceInterface interface {
	Create(projectID uuid.UUID, input *services.CreateDomainTemplateInput, createdBy uuid.UUID) (*models.DomainTemplate, error)
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
	GetByName(projectID uuid.UUID, name string) (*models.DomainTemplate, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, capability string) ([]models.DomainTemplate, int64, error)
	Update(id uuid.UUID, input *services.UpdateDomainTemplateInput) (*models.DomainTemplate, error)
	Delete(id uuid.UUID) error
	GetManifests(id uuid.UUID) (*services.DomainTemplateManifests, error)
	PreviewChanges(id uuid.UUID, input *services.UpdateDomainTemplateInput, userID uuid.UUID, opts *services.PreviewChangesOptions) (*services.DomainTemplatePreviewResult, error)
	PreviewCreate(projectID uuid.UUID, input *services.CreateDomainTemplateInput, userID uuid.UUID, opts *services.PreviewChangesOptions) (*services.DomainTemplateCreatePreviewResult, error)
}

// MetricsServiceInterface defines the public methods of MetricsService.
type MetricsServiceInterface interface {
	TestConnection(ctx context.Context, projectID uuid.UUID) (*services.TestConnectionResult, error)
	GetRouteMetrics(ctx context.Context, projectID, routeID uuid.UUID, rangeSpec string) (*services.RouteMetricsResult, error)
	GetDomainMetrics(ctx context.Context, projectID, domainID uuid.UUID, rangeSpec string) (*services.DomainMetricsResult, error)
	StreamL4Metrics(ctx context.Context, projectID, streamID string) (services.L4Metrics, error)
}

// LogsServiceInterface defines the public methods of LogsService.
type LogsServiceInterface interface {
	TestConnection(ctx context.Context, projectID uuid.UUID) (*services.LogsTestResult, error)
	RouteLogs(ctx context.Context, projectID, routeID uuid.UUID, req services.LogsRequest) (*services.LogsResult, error)
	DomainLogs(ctx context.Context, projectID, domainID uuid.UUID, req services.LogsRequest) (*services.LogsResult, error)
}

// NotificationServiceInterface defines the public methods of NotificationService
type NotificationServiceInterface interface {
	List(userID uuid.UUID, unreadOnly bool, page, limit int) ([]models.Notification, int64, error)
	CountUnread(userID uuid.UUID) (int64, error)
	MarkAsRead(notificationID uuid.UUID, userID uuid.UUID) error
	MarkAllAsRead(userID uuid.UUID) error
}

// PresetServiceInterface defines the public methods of PresetService
type PresetServiceInterface interface {
	Create(projectID uuid.UUID, input *services.CreatePresetInput) (*models.PermissionPreset, error)
	GetByID(id uuid.UUID) (*models.PermissionPreset, error)
	ListByProject(projectID uuid.UUID) ([]models.PermissionPreset, error)
	Update(projectID, id uuid.UUID, input *services.UpdatePresetInput) (*models.PermissionPreset, error)
	Delete(projectID, id uuid.UUID) error
	SeedBuiltinPresets(projectID uuid.UUID) error
}

// ProjectNamespaceServiceInterface defines the public methods of ProjectNamespaceService
type ProjectNamespaceServiceInterface interface {
	Create(projectID uuid.UUID, input *services.CreateProjectNamespaceInput) (*models.ProjectNamespace, error)
	Update(id uuid.UUID, input *services.UpdateProjectNamespaceInput) (*models.ProjectNamespace, error)
	GetByID(id uuid.UUID) (*models.ProjectNamespace, error)
	GetByProjectAndNamespace(projectID uuid.UUID, namespace string) (*models.ProjectNamespace, error)
	ListByProjectID(projectID uuid.UUID) ([]models.ProjectNamespace, error)
	ListByCapability(projectID uuid.UUID, capability string) ([]models.ProjectNamespace, error)
	Delete(id uuid.UUID) error
	IsNamespaceManaged(projectID uuid.UUID, namespace string) (bool, error)
	EnsureReferenceGrant(id uuid.UUID) error
}

// ProjectServiceInterface defines the public methods of ProjectService
type ProjectServiceInterface interface {
	Create(input *services.CreateProjectInput, createdBy uuid.UUID) (*models.Project, error)
	GetByID(id uuid.UUID) (*models.Project, error)
	List(userID uuid.UUID, userRole models.UserRole, page, limit int, search string, labels map[string]string) ([]models.Project, int64, error)
	Update(id uuid.UUID, input *services.UpdateProjectInput) (*models.Project, error)
	Delete(id uuid.UUID) error
	ForceDelete(id uuid.UUID) error
	TestConnection(id uuid.UUID) (bool, string, string, error)
	GetDecryptedToken(id uuid.UUID) (string, error)
	GetDecryptedClientKey(id uuid.UUID) (string, error)
	AddAdmin(projectID, userID uuid.UUID) error
	RemoveAdmin(projectID, userID uuid.UUID) error
	ListAdmins(projectID uuid.UUID) ([]models.User, error)
	IsAdmin(projectID, userID uuid.UUID) (bool, error)
}

// RouteApprovalReader is the slice of RouteService that
// ClientAttachmentHandler uses: it enriches an attachment response with the
// route's domain name and the approval currently open against it. Phase 2E
// Task 8 split it out of the 32-method RouteServiceInterface, which that
// handler declared in full to call two methods.
type RouteApprovalReader interface {
	GetDomainName(domainID uuid.UUID) (string, error)
	GetApprovalIDForEntity(entityType models.ApprovalEntityType, entityID uuid.UUID) (*uuid.UUID, error)
}

// RouteReader is the read side of RouteService: fetching a route, its four
// attached policies, the lists, the effective IP allowlist, and the matcher
// conflict check that runs before a write.
type RouteReader interface {
	RouteApprovalReader

	GetByID(id uuid.UUID) (*models.Route, error)
	GetSecurityPolicy(routeID uuid.UUID) (*models.SecurityPolicy, error)
	GetBackendTrafficPolicy(routeID uuid.UUID) (*models.BackendTrafficPolicy, error)
	GetEnvoyExtensionPolicy(routeID uuid.UUID) (*models.EnvoyExtensionPolicy, error)
	GetWafPolicy(routeID uuid.UUID) (*models.WafPolicy, error)
	ListByDomainID(domainID uuid.UUID, page, limit int, teamID *uuid.UUID, status string, search string, searchField string, labels map[string]string) ([]models.Route, int64, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, filters services.RouteListFilters) ([]models.Route, int64, error)
	ListByStreamID(projectID, streamID uuid.UUID, page, limit int, teamID *uuid.UUID, status string) ([]models.Route, int64, error)
	GetForStream(projectID, streamID, routeID uuid.UUID) (*models.Route, error)
	GetEffectiveIPAllowlist(routeID uuid.UUID) ([]services.EffectiveIPEntry, error)
	CheckMatcherConflicts(domainID uuid.UUID, match models.RouteMatch, excludeRouteID *uuid.UUID) ([]services.ConflictResult, error)
}

// RouteWriter is the write side of RouteService. Each of these four opens or
// advances an approval; none of them touches Kubernetes directly except
// Deploy.
type RouteWriter interface {
	Create(domainID uuid.UUID, input *services.CreateRouteInput, createdBy uuid.UUID) (*models.Route, error)
	CreateForStream(projectID, streamID uuid.UUID, input *services.CreateRouteInput, createdBy uuid.UUID) (*models.Route, error)
	Update(id uuid.UUID, input *services.UpdateRouteInput, submittedBy uuid.UUID) (*models.Route, error)
	Delete(id uuid.UUID, submittedBy uuid.UUID) (*models.Route, error)
	Deploy(id uuid.UUID, deployedBy uuid.UUID) (*models.Route, error)
}

// RoutePreviewer renders what a route would become without writing anything:
// the manifests for an existing route, and the diff for a proposed create,
// update or delete.
type RoutePreviewer interface {
	GenerateYAML(id uuid.UUID) (string, error)
	GenerateYAMLs(id uuid.UUID) (*services.RouteYAMLs, error)
	GenerateStreamYAMLs(projectID, streamID uuid.UUID) (*services.StreamYAMLs, error)
	PreviewCreate(domainID uuid.UUID, input *services.CreateRouteInput) (*services.PreviewCreateResult, error)
	PreviewUpdate(routeID uuid.UUID, input *services.UpdateRouteInput) (*services.PreviewUpdateResult, error)
	PreviewDelete(routeID uuid.UUID) (*services.PreviewDeleteResult, error)
	PreviewCreateForStream(projectID, streamID uuid.UUID, input *services.CreateRouteInput) (*services.PreviewCreateResult, error)
	PreviewUpdateForStream(routeID uuid.UUID, input *services.UpdateRouteInput) (*services.PreviewUpdateResult, error)
}

// RouteHandlerService is RouteHandler's dependency: the three roles above and
// nothing else. It is consumer-sized rather than type-sized -- the handler
// calls exactly these twenty methods, which is why RouteServiceInterface's
// SetKubernetesService is gone from it rather than merely unused.
type RouteHandlerService interface {
	RouteReader
	RouteWriter
	RoutePreviewer
}

// RouteVersionServiceInterface defines the public methods of RouteVersionService
type RouteVersionServiceInterface interface {
	CreateVersion(route *models.Route, approval *models.Approval, deployedBy uuid.UUID) error
	ListVersions(routeID uuid.UUID, page, limit int) ([]models.RouteVersion, int64, error)
	GetVersion(routeID uuid.UUID, version int) (*models.RouteVersion, error)
	Rollback(routeID uuid.UUID, targetVersion int, submittedBy uuid.UUID) (*models.Route, error)
}

// ProxyJWTServiceInterface defines the public methods of ProxyJWTService
type ProxyJWTServiceInterface interface {
	SignIn(ctx context.Context, h http.Header) (*services.ProxySignIn, error)
}

// SignInSettingsServiceInterface defines the public methods of
// SignInSettingsService
type SignInSettingsServiceInterface interface {
	GetPolicy() (*services.SignInPolicyView, error)
	UpdatePolicy(in services.SignInPolicyInput) (*services.SignInPolicyView, error)
	GetJWT() (*services.JWTSettings, error)
	UpdateJWT(in services.JWTSettingsInput) (*services.JWTSettings, error)
	TestJWT(ctx context.Context, h http.Header, p services.JWTProviderInput) (*proxyjwt.ProbeResult, error)
}

// SSOServiceInterface defines the public methods of SSOService
type SSOServiceInterface interface {
	GetPublicConfig() (*services.SSOPublicConfig, error)
	GetConfig() (*models.SSOConfig, error)
	UpdateConfig(input services.SSOConfigInput) (*models.SSOConfig, error)
	DisableSSO() error
	GetAuthorizeURL(callbackURL string) (string, error)
	HandleCallback(ctx context.Context, code, state, callbackURL string) (*services.SSOCallbackResult, error)
	ShouldForceSSO(email string, role models.UserRole) bool
}

// SystemSettingsServiceInterface defines the public methods of SystemSettingsService
type SystemSettingsServiceInterface interface {
	Get() (*models.SystemSettings, error)
	GetResponse() (*services.SystemSettingsResponse, error)
	Update(input services.SystemSettingsInput) (*services.SystemSettingsResponse, error)
	GetJWTExpiry() time.Duration
	GetRefreshTokenExpiry() time.Duration
	GetBaseURL() string
	GetLogLevel() string
}

// TeamEmailInviteServiceInterface defines the public methods of TeamEmailInviteService
type TeamEmailInviteServiceInterface interface {
	AddMemberByEmail(teamID uuid.UUID, email string, invitedBy uuid.UUID) (*services.AddMemberResult, error)
	ListInvites(teamID uuid.UUID) ([]models.TeamEmailInvite, error)
	DeleteInvite(inviteID uuid.UUID) error
	ListAllInvites() ([]models.TeamEmailInvite, error)
}

// TeamServiceInterface defines the public methods of TeamService
type TeamServiceInterface interface {
	Create(input *services.CreateTeamInput) (*models.Team, error)
	GetByID(id uuid.UUID) (*models.Team, error)
	List() ([]models.Team, error)
	Update(id uuid.UUID, input *services.UpdateTeamInput) (*models.Team, error)
	Delete(id uuid.UUID) error
	AddMember(teamID, userID uuid.UUID) error
	RemoveMember(teamID, userID uuid.UUID) error
	ListMembers(teamID uuid.UUID) ([]models.User, error)
	AssignTeamToProject(projectID uuid.UUID, input *services.AssignTeamInput) (*models.ProjectTeamRole, error)
	UpdateTeamPresets(projectID, teamID uuid.UUID, input *services.UpdateTeamPresetsInput) (*models.ProjectTeamRole, error)
	RemoveTeamFromProject(projectID, teamID uuid.UUID) error
	ListProjectTeams(projectID uuid.UUID) ([]models.ProjectTeamRole, error)
	GetProjectTeamRole(projectID, teamID uuid.UUID) (*models.ProjectTeamRole, error)
	GetUserTeamsInProject(projectID, userID uuid.UUID) ([]models.ProjectTeamRole, error)
	GetUserTeams(userID uuid.UUID) ([]models.Team, error)
	HasPermissionInProject(projectID, userID uuid.UUID, perm models.Permission) (bool, error)
	ListTeamProjects(teamID uuid.UUID) ([]models.ProjectTeamRole, error)
	ListProjectMembers(projectID uuid.UUID, search string) ([]models.User, error)
}

// TopologyServiceInterface is the read-only topology aggregator.
type TopologyServiceInterface interface {
	GetProjectTopology(ctx context.Context, projectID uuid.UUID) (*services.ProjectTopologyResponse, error)
	GetDomainTopology(ctx context.Context, projectID, domainID uuid.UUID) (*services.DomainTopologyResponse, error)
}

// UserServiceInterface defines the public methods of UserService
type UserServiceInterface interface {
	Create(input *services.CreateUserInput) (*models.User, error)
	GetByID(id uuid.UUID) (*models.User, error)
	List(page, limit int, role string) ([]models.User, int64, error)
	Update(id uuid.UUID, input *services.UpdateUserInput) (*models.User, error)
	Delete(id uuid.UUID) error
	SeedDefaultAdmin(username, password, email string) error
}

// Compile-time interface satisfaction checks
var _ AIServiceInterface = (*services.AIService)(nil)
var _ ApprovalServiceInterface = (*services.ApprovalService)(nil)
var _ AuditServiceInterface = (*services.AuditService)(nil)
var _ AuthServiceInterface = (*services.AuthService)(nil)
var _ CertificateIssuerServiceInterface = (*services.CertificateIssuerService)(nil)
var _ StreamServiceInterface = (*services.StreamService)(nil)
var _ StreamViewServiceInterface = (*services.StreamViewService)(nil)
var _ CommentServiceInterface = (*services.CommentService)(nil)
var _ DNSCredentialServiceInterface = (*services.DNSCredentialService)(nil)
var _ DNSHostedZoneServiceInterface = (*services.DNSHostedZoneService)(nil)
var _ IssuerGrantServiceInterface = (*services.IssuerGrantService)(nil)
var _ ManagedCertificateServiceInterface = (*services.ManagedCertificateService)(nil)
var _ DNSRecordServiceInterface = (*services.DNSRecordService)(nil)
var _ DomainServiceInterface = (*services.DomainService)(nil)
var _ DomainReader = (*services.DomainService)(nil)
var _ DomainPolicyReader = (*services.DomainService)(nil)
var _ DomainTemplateServiceInterface = (*services.DomainTemplateService)(nil)
var _ TemplateDomainLister = (*services.DomainTemplateService)(nil)
var _ TemplateReader = (*services.DomainTemplateService)(nil)
var _ TemplateModuleManager = (*services.DynamicModules)(nil)
var _ MetricsServiceInterface = (*services.MetricsService)(nil)
var _ LogsServiceInterface = (*services.LogsService)(nil)
var _ NotificationServiceInterface = (*services.NotificationService)(nil)
var _ PresetServiceInterface = (*services.PresetService)(nil)
var _ ProjectNamespaceServiceInterface = (*services.ProjectNamespaceService)(nil)
var _ ProjectServiceInterface = (*services.ProjectService)(nil)
var _ RouteHandlerService = (*services.RouteService)(nil)
var _ RouteApprovalReader = (*services.RouteService)(nil)
var _ RouteVersionServiceInterface = (*services.RouteVersionService)(nil)
var _ ProxyJWTServiceInterface = (*services.ProxyJWTService)(nil)
var _ SSOServiceInterface = (*services.SSOService)(nil)
var _ SystemSettingsServiceInterface = (*services.SystemSettingsService)(nil)
var _ TeamEmailInviteServiceInterface = (*services.TeamEmailInviteService)(nil)
var _ TeamServiceInterface = (*services.TeamService)(nil)
var _ TopologyServiceInterface = (*services.TopologyService)(nil)
var _ UserServiceInterface = (*services.UserService)(nil)
var _ ProjectVersionServiceInterface = (*services.ProjectVersionService)(nil)

// ProjectVersionServiceInterface defines the public methods of ProjectVersionService.
type ProjectVersionServiceInterface interface {
	Get(ctx context.Context, projectID uuid.UUID, forceRefresh bool) (*services.VersionInfo, error)
	Invalidate(projectID uuid.UUID)
}
