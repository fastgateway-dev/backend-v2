package repository

import (
	"context"
	"encoding/json"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
)

// APITokenRepositoryInterface defines the interface for API token repository operations
type APITokenRepositoryInterface interface {
	Create(token *models.APIToken) error
	GetByID(id uuid.UUID) (*models.APIToken, error)
	GetByTokenHash(hash string) (*models.APIToken, error)
	ListByUserID(userID uuid.UUID) ([]models.APIToken, error)
	CountByUserID(userID uuid.UUID) (int64, error)
	UpdateLastUsed(id uuid.UUID) error
	Delete(id uuid.UUID) error
	DeleteExpired() error
}

// ApprovalPolicyRepositoryInterface defines the interface for approval policy repository operations
type ApprovalPolicyRepositoryInterface interface {
	GetByProjectAndEntity(projectID uuid.UUID, entityType string, action *string) (*models.ApprovalPolicy, error)
	GetByID(id uuid.UUID) (*models.ApprovalPolicy, error)
	ListByProjectID(projectID uuid.UUID) ([]models.ApprovalPolicy, error)
	Create(policy *models.ApprovalPolicy) error
	Update(policy *models.ApprovalPolicy) error
	Upsert(policy *models.ApprovalPolicy) error
	Delete(id uuid.UUID) error
	SeedDefaults(projectID uuid.UUID) error
}

// UnifiedApprovalRepositoryInterface defines the interface for unified approval repository operations
type UnifiedApprovalRepositoryInterface interface {
	Create(approval *models.Approval) error
	GetByID(id uuid.UUID) (*models.Approval, error)
	Update(approval *models.Approval) error
	SetAIReview(id uuid.UUID, aiReview json.RawMessage) error
	ListByProjectID(projectID uuid.UUID, page, limit int, status, entityType string) ([]models.Approval, int64, error)
	CountPendingByProjectID(projectID uuid.UUID) (int64, error)
	GetPendingByEntityID(entityType models.ApprovalEntityType, entityID uuid.UUID) (*models.Approval, error)
	GetLatestApprovedByEntityID(entityType models.ApprovalEntityType, entityID uuid.UUID) (*models.Approval, error)
	DeleteByEntityID(entityType models.ApprovalEntityType, entityID uuid.UUID) error
	CreateStage(stage *models.ApprovalStage) error
	UpdateStage(stage *models.ApprovalStage) error
	GetStageByID(id uuid.UUID) (*models.ApprovalStage, error)
}

// AuditLogRepositoryInterface defines the interface for audit log repository operations
type AuditLogRepositoryInterface interface {
	Create(log *models.AuditLog) error
	ListByProjectID(projectID uuid.UUID, page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)
	ExportByProjectID(projectID uuid.UUID, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error)
	DeleteOlderThan(projectID uuid.UUID, days int) (int64, error)
	ListSystem(page, limit int, resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, int64, error)
	ExportSystem(resourceType, action string, userID *uuid.UUID) ([]models.AuditLog, error)
	DeleteSystemOlderThan(days int) (int64, error)
}

// BackendTrafficPolicyRepositoryInterface defines the interface for backend traffic policy repository operations
type BackendTrafficPolicyRepositoryInterface interface {
	Create(policy *models.BackendTrafficPolicy) error
	GetByID(id uuid.UUID) (*models.BackendTrafficPolicy, error)
	GetByRouteID(routeID uuid.UUID) (*models.BackendTrafficPolicy, error)
	GetByDomainID(domainID uuid.UUID) (*models.BackendTrafficPolicy, error)
	ListByProjectID(projectID uuid.UUID) ([]models.BackendTrafficPolicy, error)
	Update(policy *models.BackendTrafficPolicy) error
	Delete(id uuid.UUID) error
	DeleteByRouteID(routeID uuid.UUID) error
	DeleteByDomainID(domainID uuid.UUID) error
	ExistsByRouteID(routeID uuid.UUID) (bool, error)
	ExistsByDomainID(domainID uuid.UUID) (bool, error)
	Upsert(policy *models.BackendTrafficPolicy) error
}

// ClientAttachmentRepositoryInterface defines the interface for client attachment repository operations
type ClientAttachmentRepositoryInterface interface {
	Create(attachment *models.ClientRouteAttachment) error
	GetByID(id uuid.UUID) (*models.ClientRouteAttachment, error)
	Update(attachment *models.ClientRouteAttachment) error
	Delete(id uuid.UUID) error
	GetByClientAndRoute(clientID, routeID uuid.UUID) (*models.ClientRouteAttachment, error)
	ListByClientID(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListByRouteID(routeID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListActiveByRouteID(routeID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListApprovedByRouteID(routeID uuid.UUID) ([]models.ClientRouteAttachment, error)
	UpdateStatusByRouteID(routeID uuid.UUID, fromStatus, toStatus models.AttachmentStatus) error
	CountByClientID(clientID uuid.UUID) (int64, error)
	ListActiveByClientIDWithIPAllowlist(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListActiveByClientIDWithAPIKey(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListActiveByClientIDWithJWT(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
	CountMTLSAttachmentsByClientID(clientID uuid.UUID) (int64, error)
	CountMTLSAttachmentsByDomainID(domainID uuid.UUID) (int64, error)
	GetMTLSClientsForDomain(domainID uuid.UUID) ([]models.Client, error)
	ListActiveByClientIDWithMTLS(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
	ListActiveByClientIDWithHeaderAuth(clientID uuid.UUID) ([]models.ClientRouteAttachment, error)
}

// ClientIPRepositoryInterface defines the interface for client IP repository operations
type ClientIPRepositoryInterface interface {
	Create(ip *models.ClientIPAddress) error
	GetByID(id uuid.UUID) (*models.ClientIPAddress, error)
	Delete(id uuid.UUID) error
	ListByClientID(clientID uuid.UUID) ([]models.ClientIPAddress, error)
	CountByClientID(clientID uuid.UUID) (int64, error)
}

// ClientHeaderRepositoryInterface defines the interface for client header repository operations
type ClientHeaderRepositoryInterface interface {
	Create(header *models.ClientHeader) error
	GetByID(id uuid.UUID) (*models.ClientHeader, error)
	Delete(id uuid.UUID) error
	ListByClientID(clientID uuid.UUID) ([]models.ClientHeader, error)
	CountByClientID(clientID uuid.UUID) (int64, error)
}

// ClientRepositoryInterface defines the interface for client repository operations
type ClientRepositoryInterface interface {
	Create(client *models.Client) error
	GetByID(id uuid.UUID) (*models.Client, error)
	Update(client *models.Client) error
	Delete(id uuid.UUID) error
	List(page, limit int, teamID *uuid.UUID) ([]models.Client, int64, error)
	ExistsByName(name string) (bool, error)
	ExistsByNameExcluding(name string, excludeID uuid.UUID) (bool, error)
	ListByTeamIDs(teamIDs []uuid.UUID) ([]models.Client, error)
	GetByManagedCertificateID(certID uuid.UUID) (*models.Client, error)
}

// CommentRepositoryInterface defines the interface for comment repository operations
type CommentRepositoryInterface interface {
	Create(comment *models.ApprovalComment) error
	ListByApprovalID(approvalID uuid.UUID) ([]models.ApprovalComment, error)
	CountByApprovalID(approvalID uuid.UUID) (int64, error)
}

// DomainRepositoryInterface defines the interface for domain repository operations
type DomainRepositoryInterface interface {
	Create(domain *models.Domain) error
	GetByID(id uuid.UUID) (*models.Domain, error)
	GetByIDs(ids []uuid.UUID) ([]models.Domain, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, search string, status string, labels map[string]string) ([]models.Domain, int64, error)
	Update(domain *models.Domain) error
	Delete(id uuid.UUID) error
	ExistsByHostname(projectID uuid.UUID, hostname string) (bool, error)
	ListByTemplateID(templateID uuid.UUID) ([]models.Domain, error)
	CountByProjectID(projectID uuid.UUID) (int, error)
	// CountRoutes returns how many routes the domain still has.
	CountRoutes(domainID uuid.UUID) (int64, error)
	ListByManagedCertificateID(certID uuid.UUID) ([]models.Domain, error)
	ListByManagedCertificateIDs(certIDs []uuid.UUID) ([]models.Domain, error)
}

// DomainSettingsRepositoryInterface defines the interface for domain settings repository operations
type DomainSettingsRepositoryInterface interface {
	Create(settings *models.DomainSettings) error
	GetByID(id uuid.UUID) (*models.DomainSettings, error)
	GetByDomainID(domainID uuid.UUID) (*models.DomainSettings, error)
	ListByProjectID(projectID uuid.UUID) ([]models.DomainSettings, error)
	Update(settings *models.DomainSettings) error
	Delete(id uuid.UUID) error
	DeleteByDomainID(domainID uuid.UUID) error
	ExistsByDomainID(domainID uuid.UUID) (bool, error)
	Upsert(settings *models.DomainSettings) error
}

// DomainDNSRecordRepositoryInterface defines the interface for domain DNS record repository operations
type DomainDNSRecordRepositoryInterface interface {
	Create(rec *models.DomainDNSRecord) error
	GetByDomainID(domainID uuid.UUID) (*models.DomainDNSRecord, error)
	ListByProjectID(projectID uuid.UUID) ([]models.DNSRecordListItem, error)
	HostnameClaimExists(hostname string, zoneID, excludeDomainID uuid.UUID) (bool, error)
	Update(rec *models.DomainDNSRecord) error
	DeleteByDomainID(domainID uuid.UUID) error
	CountByZone(zoneID uuid.UUID) (int64, error)
}

// DomainTemplateRepositoryInterface defines the interface for domain template repository operations
type DomainTemplateRepositoryInterface interface {
	Create(dt *models.DomainTemplate) error
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
	GetByName(projectID uuid.UUID, name string) (*models.DomainTemplate, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, capability string) ([]models.DomainTemplate, int64, error)
	ListByExposureType(projectID uuid.UUID, exposureType models.ExposureType) ([]models.DomainTemplate, error)
	Update(dt *models.DomainTemplate) error
	Delete(id uuid.UUID) error
	ExistsByName(projectID uuid.UUID, name string) (bool, error)
}

// EnvoyExtensionPolicyRepositoryInterface defines the interface for envoy extension policy repository operations
type EnvoyExtensionPolicyRepositoryInterface interface {
	Create(policy *models.EnvoyExtensionPolicy) error
	GetByID(id uuid.UUID) (*models.EnvoyExtensionPolicy, error)
	GetByRouteID(routeID uuid.UUID) (*models.EnvoyExtensionPolicy, error)
	GetByDomainID(domainID uuid.UUID) (*models.EnvoyExtensionPolicy, error)
	ListByProjectID(projectID uuid.UUID) ([]models.EnvoyExtensionPolicy, error)
	Update(policy *models.EnvoyExtensionPolicy) error
	Delete(id uuid.UUID) error
	DeleteByRouteID(routeID uuid.UUID) error
	DeleteByDomainID(domainID uuid.UUID) error
	ExistsByRouteID(routeID uuid.UUID) (bool, error)
	ExistsByDomainID(domainID uuid.UUID) (bool, error)
	Upsert(policy *models.EnvoyExtensionPolicy) error
}

// NotificationRepositoryInterface defines the interface for notification repository operations
type NotificationRepositoryInterface interface {
	Create(notification *models.Notification) error
	ListByUserID(userID uuid.UUID, unreadOnly bool, page, limit int) ([]models.Notification, int64, error)
	CountUnread(userID uuid.UUID) (int64, error)
	MarkAsRead(id uuid.UUID, userID uuid.UUID) error
	MarkAllAsRead(userID uuid.UUID) error
}

// PresetRepositoryInterface defines the interface for preset repository operations
type PresetRepositoryInterface interface {
	Create(preset *models.PermissionPreset) error
	GetByID(id uuid.UUID) (*models.PermissionPreset, error)
	GetByProjectAndName(projectID uuid.UUID, name string) (*models.PermissionPreset, error)
	ListByProject(projectID uuid.UUID) ([]models.PermissionPreset, error)
	Update(preset *models.PermissionPreset) error
	Delete(id uuid.UUID) error
	IsPresetInUse(presetID uuid.UUID) (bool, error)
	SeedBuiltinPresets(projectID uuid.UUID) error
}

// ProjectNamespaceRepositoryInterface defines the interface for project namespace repository operations
type ProjectNamespaceRepositoryInterface interface {
	Create(ns *models.ProjectNamespace) error
	GetByID(id uuid.UUID) (*models.ProjectNamespace, error)
	GetByProjectAndNamespace(projectID uuid.UUID, namespace string) (*models.ProjectNamespace, error)
	ListByProjectID(projectID uuid.UUID) ([]models.ProjectNamespace, error)
	ListByCapability(projectID uuid.UUID, capability string) ([]models.ProjectNamespace, error)
	Update(ns *models.ProjectNamespace) error
	Delete(id uuid.UUID) error
	ExistsByProjectAndNamespace(projectID uuid.UUID, namespace string) (bool, error)
}

// ProjectRepositoryInterface defines the interface for project repository operations
type ProjectRepositoryInterface interface {
	Create(project *models.Project) error
	GetByID(id uuid.UUID) (*models.Project, error)
	GetByIDWithCounts(id uuid.UUID) (*models.Project, error)
	List(page, limit int) ([]models.Project, int64, error)
	ListByUserAccess(userID uuid.UUID, userRole models.UserRole, page, limit int, search string, labels map[string]string) ([]models.Project, int64, error)
	Update(project *models.Project) error
	Delete(id uuid.UUID) error
	AddAdmin(projectID, userID uuid.UUID) error
	RemoveAdmin(projectID, userID uuid.UUID) error
	ListAdmins(projectID uuid.UUID) ([]models.User, error)
	IsAdmin(projectID, userID uuid.UUID) (bool, error)
	Count() (int, error)
	FindByConnectionType(connectionType string) (*models.Project, error)
	// CountDeployedResources counts the project's children that put objects
	// in a cluster (or a control-plane Certificate), so Delete can refuse
	// while any remain.
	CountDeployedResources(projectID uuid.UUID) (ProjectResourceCounts, error)
}

// ProjectResourceCounts is what a project still has deployed. A project is
// only empty when every count is zero.
type ProjectResourceCounts struct {
	Domains             int64
	Streams             int64
	ManagedCertificates int64
}

// Empty reports whether nothing is left.
func (c ProjectResourceCounts) Empty() bool {
	return c.Domains == 0 && c.Streams == 0 && c.ManagedCertificates == 0
}

// RouteListFilters carries optional filters for project-scoped route listing.
type RouteListFilters struct {
	BackendService   string     // matches config.backends[].service (and mirrors if IncludeMirrors)
	BackendNamespace string     // matches config.backends[].namespace (and mirrors if IncludeMirrors)
	IncludeMirrors   bool       // also match config.mirrors[]
	Statuses         []string   // empty = all statuses
	TeamID           *uuid.UUID // optional team scope
	DomainID         *uuid.UUID // optional further restriction
}

// RouteRepositoryInterface defines the interface for route repository operations
type RouteRepositoryInterface interface {
	Create(route *models.Route) error
	GetByID(id uuid.UUID) (*models.Route, error)
	GetByIDs(ids []uuid.UUID) ([]models.Route, error)
	GetByIDWithApproval(id uuid.UUID) (*models.Route, error)
	ListByDomainID(domainID uuid.UUID, page, limit int, teamID *uuid.UUID, status string, search string, searchField string, labels map[string]string) ([]models.Route, int64, error)
	ListByProjectID(projectID uuid.UUID, page, limit int, filters RouteListFilters) ([]models.Route, int64, error)
	Update(route *models.Route) error
	Delete(id uuid.UUID) error
	ExistsByName(domainID uuid.UUID, name string) (bool, error)
	ExistsByStreamAndName(streamID uuid.UUID, name string) (bool, error)
	ListByStreamID(streamID uuid.UUID, page, limit int, teamID *uuid.UUID, status string) ([]models.Route, int64, error)
	GetActiveRoutesByDomainID(domainID uuid.UUID) ([]models.Route, error)
	CountByDomainID(domainID uuid.UUID) (int, error)
	CountByStreamID(streamID uuid.UUID) (int64, error)
	ListActiveByStreamID(streamID uuid.UUID) ([]models.Route, error)
}

// RouteVersionRepositoryInterface defines the interface for route version repository operations
type RouteVersionRepositoryInterface interface {
	Create(version *models.RouteVersion) error
	GetByRouteIDAndVersion(routeID uuid.UUID, version int) (*models.RouteVersion, error)
	ListByRouteID(routeID uuid.UUID, page, limit int) ([]models.RouteVersion, int64, error)
	GetMaxVersion(routeID uuid.UUID) (int, error)
}

// SecurityPolicyRepositoryInterface defines the interface for security policy repository operations
type SecurityPolicyRepositoryInterface interface {
	Create(policy *models.SecurityPolicy) error
	GetByID(id uuid.UUID) (*models.SecurityPolicy, error)
	GetByRouteID(routeID uuid.UUID) (*models.SecurityPolicy, error)
	ListByProjectID(projectID uuid.UUID) ([]models.SecurityPolicy, error)
	Update(policy *models.SecurityPolicy) error
	Delete(id uuid.UUID) error
	DeleteByRouteID(routeID uuid.UUID) error
	ExistsByRouteID(routeID uuid.UUID) (bool, error)
	Upsert(policy *models.SecurityPolicy) error
}

// SSOConfigRepositoryInterface defines the interface for SSO config repository operations
type SSOConfigRepositoryInterface interface {
	Get() (*models.SSOConfig, error)
	UpdateOIDC(cfg *models.SSOConfig, endForced func(before, after *models.SSOConfig) bool) (*models.SSOConfig, error)
	DisableOIDC(endForced func(before, after *models.SSOConfig) bool) error
	UpdatePolicy(p models.SignInPolicy, endForced func(before, after *models.SSOConfig) bool) error
	ListJWTProviders() ([]models.SignInJWTProvider, error)
	UpdateJWT(enabled bool, ps []models.SignInJWTProvider, endForced func(before, after *models.SSOConfig) bool) error
}

// SystemSettingsRepositoryInterface defines the interface for system settings repository operations
type SystemSettingsRepositoryInterface interface {
	Get() (*models.SystemSettings, error)
	Update(settings *models.SystemSettings) error
}

// TeamEmailInviteRepositoryInterface defines the interface for team email invite repository operations
type TeamEmailInviteRepositoryInterface interface {
	Create(invite *models.TeamEmailInvite) error
	GetByEmail(email string) ([]models.TeamEmailInvite, error)
	ListByTeam(teamID uuid.UUID) ([]models.TeamEmailInvite, error)
	Delete(id uuid.UUID) error
	ListAll() ([]models.TeamEmailInvite, error)
}

// TeamRepositoryInterface defines the interface for team repository operations
type TeamRepositoryInterface interface {
	Create(team *models.Team) error
	GetByID(id uuid.UUID) (*models.Team, error)
	List() ([]models.Team, error)
	Update(team *models.Team) error
	Delete(id uuid.UUID) error
	AddMember(teamID, userID uuid.UUID) error
	RemoveMember(teamID, userID uuid.UUID) error
	ListMembers(teamID uuid.UUID) ([]models.User, error)
	IsMember(teamID, userID uuid.UUID) (bool, error)
	GetTeamsByUserID(userID uuid.UUID) ([]models.Team, error)
	AssignTeamToProject(projectID, teamID uuid.UUID, presetIDs []uuid.UUID) error
	UpdateTeamPresets(projectID, teamID uuid.UUID, presetIDs []uuid.UUID) error
	RemoveTeamFromProject(projectID, teamID uuid.UUID) error
	ListProjectTeams(projectID uuid.UUID) ([]models.ProjectTeamRole, error)
	GetProjectTeamRole(projectID, teamID uuid.UUID) (*models.ProjectTeamRole, error)
	GetUserTeamsInProject(projectID, userID uuid.UUID) ([]models.ProjectTeamRole, error)
	HasPermissionInProject(projectID, userID uuid.UUID, perm models.Permission) (bool, error)
	HasPermissionInAnyProject(userID uuid.UUID, perm models.Permission) (bool, error)
	HasAnyRoleInProject(projectID, userID uuid.UUID) (bool, error)
	GetUserPermissionsInProject(projectID, userID uuid.UUID) ([]string, error)
	ListTeamProjects(teamID uuid.UUID) ([]models.ProjectTeamRole, error)
}

// UserRepositoryInterface defines the interface for user repository operations
type UserRepositoryInterface interface {
	Create(user *models.User) error
	GetByID(id uuid.UUID) (*models.User, error)
	GetByUsername(username string) (*models.User, error)
	GetByEmail(email string) (*models.User, error)
	List(page, limit int, role string) ([]models.User, int64, error)
	Update(user *models.User) error
	Delete(id uuid.UUID) error
	GetByProviderSubject(subject string) (*models.User, error)
	Count() (int, error)
	BumpTokenVersion(id uuid.UUID) (int, error)
	ChangePassword(user *models.User, newHash string) (int, error)
	FindByEmailFold(email string) ([]models.User, error)
	CountPasswordOwners() (int, error)
}

// WafPolicyRepositoryInterface defines the interface for WAF policy repository operations
type WafPolicyRepositoryInterface interface {
	Create(policy *models.WafPolicy) error
	GetByID(id uuid.UUID) (*models.WafPolicy, error)
	GetByRouteID(routeID uuid.UUID) (*models.WafPolicy, error)
	ListByProjectID(projectID uuid.UUID) ([]models.WafPolicy, error)
	Update(policy *models.WafPolicy) error
	Delete(id uuid.UUID) error
	DeleteByRouteID(routeID uuid.UUID) error
	ExistsByRouteID(routeID uuid.UUID) (bool, error)
	Upsert(policy *models.WafPolicy) error
}

// ApprovalStageReviewRepositoryInterface handles approval stage review operations
type ApprovalStageReviewRepositoryInterface interface {
	Create(review *models.ApprovalStageReview) error
	CountByStageAndDecision(stageID uuid.UUID, decision string) (int64, error)
	ListByStageID(stageID uuid.UUID) ([]models.ApprovalStageReview, error)
}

// CertificateIssuerRepositoryInterface defines the interface for certificate issuer repository operations
type CertificateIssuerRepositoryInterface interface {
	Create(c *models.CertificateIssuer) error
	GetByID(id uuid.UUID) (*models.CertificateIssuer, error)
	List() ([]models.CertificateIssuer, error)
	Update(c *models.CertificateIssuer) error
	Delete(id uuid.UUID) error
	CountByDNSCredential(dnsCredentialID uuid.UUID) (int64, error)
}

// IssuerProjectGrantRepositoryInterface defines the interface for
// issuer-project grant repository operations.
type IssuerProjectGrantRepositoryInterface interface {
	Create(g *models.IssuerProjectGrant) error
	ListByIssuer(issuerID uuid.UUID) ([]models.IssuerProjectGrant, error)
	Delete(issuerID, projectID uuid.UUID) error
	Exists(issuerID, projectID uuid.UUID) (bool, error)
	ListProjectIDsForIssuer(issuerID uuid.UUID) ([]uuid.UUID, error)
}

// DNSProviderCredentialRepositoryInterface defines the interface for DNS provider credential repository operations
type DNSProviderCredentialRepositoryInterface interface {
	Create(c *models.DNSProviderCredential) error
	GetByID(id uuid.UUID) (*models.DNSProviderCredential, error)
	List() ([]models.DNSProviderCredential, error)
	Update(c *models.DNSProviderCredential) error
	Delete(id uuid.UUID) error
}

// DNSHostedZoneRepositoryInterface defines the interface for DNS hosted zone repository operations
type DNSHostedZoneRepositoryInterface interface {
	Create(z *models.DNSHostedZone) error
	GetByID(id uuid.UUID) (*models.DNSHostedZone, error)
	List() ([]models.DNSHostedZone, error)
	Update(z *models.DNSHostedZone) error
	Delete(id uuid.UUID) error
	CountByCredential(credID uuid.UUID) (int64, error)
}

// ManagedCertificateRepositoryInterface defines the interface for managed certificate repository operations
type ManagedCertificateRepositoryInterface interface {
	Create(c *models.ManagedCertificate) error
	GetByID(id uuid.UUID) (*models.ManagedCertificate, error)
	Update(c *models.ManagedCertificate) error
	Delete(id uuid.UUID) error
	ListByProjectFiltered(projectID uuid.UUID, page, limit int, f CertificateListFilter) ([]models.ManagedCertificate, int64, error)
	ListFleet(page, limit int, f CertificateListFilter) ([]models.ManagedCertificate, int64, error)
	CountByIssuer(issuerID uuid.UUID) (int64, error)
	CountByIssuerAndProject(issuerID, projectID uuid.UUID) (int64, error)
	ListByStatuses(statuses []models.ManagedCertStatus) ([]models.ManagedCertificate, error)
	// ListAttachableClientCerts returns usage=client, status=ready
	// certificates in the given projects that are NOT already bound to any
	// client (client 1:1). Empty projectIDs -> empty slice, no query.
	ListAttachableClientCerts(projectIDs []uuid.UUID) ([]models.ManagedCertificate, error)
}

// CertificateDistributionRepositoryInterface defines the interface for certificate distribution repository operations
type CertificateDistributionRepositoryInterface interface {
	Upsert(cd *models.CertificateDistribution) error
	GetByCertificateID(certID uuid.UUID) (*models.CertificateDistribution, error)
	ListByCertificateIDs(certIDs []uuid.UUID) ([]models.CertificateDistribution, error)
}

// CertificateExportGrantRepositoryInterface defines the interface for
// certificate export grant repository operations.
type CertificateExportGrantRepositoryInterface interface {
	Create(g *models.CertificateExportGrant) error
	// ConsumeForCert atomically finds the caller's unconsumed, unexpired
	// grant for certID and marks it consumed, returning it. Returns
	// ErrExportGrantUnavailable when none is usable. Single-use.
	ConsumeForCert(certID, userID uuid.UUID) (*models.CertificateExportGrant, error)
	// HasUsableGrant reports whether userID has an unconsumed, unexpired
	// export grant for certID. Read-only -- unlike ConsumeForCert, it never
	// marks anything consumed, so callers can check "should I show
	// Download?" without spending the single-use grant.
	HasUsableGrant(certID, userID uuid.UUID) (bool, error)
	// ListUsableGrantCertIDs returns the subset of certIDs for which userID
	// has an unconsumed, unexpired grant -- one query for the whole page, no
	// per-cert N+1. Empty input returns an empty result with no query.
	ListUsableGrantCertIDs(userID uuid.UUID, certIDs []uuid.UUID) ([]uuid.UUID, error)
}

// DynamicModuleRepositoryInterface records which Envoy dynamic modules the
// gateways of each template have, and which ones an admin stopped.
type DynamicModuleRepositoryInterface interface {
	// WithTemplateLock runs fn while no other caller, on any replica, holds
	// the template's lock. It returns ErrTemplateBusy if the wait is too long.
	WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error

	// AddUse stores a use. If the owner already has the file, it can become
	// registered, but never unregistered: a live policy may still name it.
	AddUse(use *models.DynamicModuleUse) error
	// Unregister takes one use of the owner off the template's list, and returns
	// 1 if it was on it.
	Unregister(templateID uuid.UUID, owner models.ModuleOwner, name string) (int64, error)
	// DeleteUses deletes the owner's uses except the one named exceptName, and
	// returns how many.
	DeleteUses(templateID uuid.UUID, owner models.ModuleOwner, exceptName string) (int64, error)
	HasUses(templateID uuid.UUID, owner models.ModuleOwner) (bool, error)
	// ListUsers returns who uses which file on the template. An owner that is
	// deleted, but not released yet, has no name and namespace.
	ListUsers(templateID uuid.UUID) ([]models.DynamicModuleUser, error)
	// ListRegistered returns the files the template's gateways may load, one
	// entry each, by name.
	ListRegistered(templateID uuid.UUID) ([]models.RegisteredModule, error)
	SetRegistered(templateID uuid.UUID, sha256 string, registered bool) error

	IsStopped(templateID uuid.UUID, sha256 string) (bool, error)
	Stop(stopped *models.StoppedDynamicModule) error
	Allow(templateID uuid.UUID, sha256 string) error
	ListStopped(templateID uuid.UUID) ([]models.StoppedDynamicModule, error)

	// ListRoutesWithOwnExtensions returns the domain's routes that have an
	// extension or a WAF of their own, by name.
	ListRoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error)
}

// Compile-time interface satisfaction checks
var _ ApprovalStageReviewRepositoryInterface = (*ApprovalStageReviewRepository)(nil)
var _ APITokenRepositoryInterface = (*APITokenRepository)(nil)
var _ ApprovalPolicyRepositoryInterface = (*ApprovalPolicyRepository)(nil)
var _ UnifiedApprovalRepositoryInterface = (*UnifiedApprovalRepository)(nil)
var _ AuditLogRepositoryInterface = (*AuditLogRepository)(nil)
var _ BackendTrafficPolicyRepositoryInterface = (*BackendTrafficPolicyRepository)(nil)
var _ CertificateIssuerRepositoryInterface = (*CertificateIssuerRepository)(nil)
var _ CertificateDistributionRepositoryInterface = (*CertificateDistributionRepository)(nil)
var _ CertificateExportGrantRepositoryInterface = (*CertificateExportGrantRepository)(nil)
var _ ClientAttachmentRepositoryInterface = (*ClientAttachmentRepository)(nil)
var _ ClientIPRepositoryInterface = (*ClientIPRepository)(nil)
var _ ClientRepositoryInterface = (*ClientRepository)(nil)
var _ CommentRepositoryInterface = (*CommentRepository)(nil)
var _ DNSProviderCredentialRepositoryInterface = (*DNSProviderCredentialRepository)(nil)
var _ DNSHostedZoneRepositoryInterface = (*DNSHostedZoneRepository)(nil)
var _ IssuerProjectGrantRepositoryInterface = (*IssuerProjectGrantRepository)(nil)
var _ ManagedCertificateRepositoryInterface = (*ManagedCertificateRepository)(nil)
var _ DomainRepositoryInterface = (*DomainRepository)(nil)
var _ DynamicModuleRepositoryInterface = (*DynamicModuleRepository)(nil)
var _ DomainSettingsRepositoryInterface = (*DomainSettingsRepository)(nil)
var _ DomainDNSRecordRepositoryInterface = (*DomainDNSRecordRepository)(nil)
var _ DomainTemplateRepositoryInterface = (*DomainTemplateRepository)(nil)
var _ EnvoyExtensionPolicyRepositoryInterface = (*EnvoyExtensionPolicyRepository)(nil)
var _ NotificationRepositoryInterface = (*NotificationRepository)(nil)
var _ PresetRepositoryInterface = (*PresetRepository)(nil)
var _ ProjectNamespaceRepositoryInterface = (*ProjectNamespaceRepository)(nil)
var _ ProjectRepositoryInterface = (*ProjectRepository)(nil)
var _ RouteRepositoryInterface = (*RouteRepository)(nil)
var _ RouteVersionRepositoryInterface = (*RouteVersionRepository)(nil)
var _ SecurityPolicyRepositoryInterface = (*SecurityPolicyRepository)(nil)
var _ SSOConfigRepositoryInterface = (*SSOConfigRepository)(nil)
var _ SystemSettingsRepositoryInterface = (*SystemSettingsRepository)(nil)
var _ TeamEmailInviteRepositoryInterface = (*TeamEmailInviteRepository)(nil)
var _ TeamRepositoryInterface = (*TeamRepository)(nil)
var _ UserRepositoryInterface = (*UserRepository)(nil)
var _ WafPolicyRepositoryInterface = (*WafPolicyRepository)(nil)
