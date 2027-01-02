package services

import (
	"errors"
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
)

type routeQuery struct {
	routeRepo                repository.RouteRepositoryInterface
	securityPolicyRepo       repository.SecurityPolicyRepositoryInterface
	backendTrafficPolicyRepo repository.BackendTrafficPolicyRepositoryInterface
	envoyExtensionPolicyRepo repository.EnvoyExtensionPolicyRepositoryInterface
	wafPolicyRepo            repository.WafPolicyRepositoryInterface
	domainRepo               repository.DomainRepositoryInterface
	streams                  StreamReader
	projectNamespaceRepo     repository.ProjectNamespaceRepositoryInterface
	wafConfig                routeplan.WAFConfig
	capabilities             l4VersionResolver
	modules                  ModuleManager

	assembler *routeAssembler
}

// GetDomainName returns the domain name for a given domain ID (used for audit enrichment)
func (q *routeQuery) GetDomainName(domainID uuid.UUID) (string, error) {
	domain, err := q.domainRepo.GetByID(domainID)
	if err != nil {
		return "", err
	}
	return domain.Name, nil
}

// GetByID gets a route by ID
func (q *routeQuery) GetByID(id uuid.UUID) (*models.Route, error) {
	route, err := q.routeRepo.GetByIDWithApproval(id)
	if err != nil {
		return nil, err
	}
	q.populateRouteComputedFields(route)
	return route, nil
}

// populateRouteComputedFields populates computed fields (ClientCount, SecurityStatus) for a route
//
// NOT one of Task 4's six ripple call sites: countClientAttachments now
// returns (int, error), but this helper is void-returning and shared by
// GetByID and both route-list populators, so propagating the error here would
// require a signature change to all of those, which is out of this task's
// declared scope. That is an acceptable place to stop: ClientCount is a
// display-only computed field on the route DTO, not a security gate (unlike
// route_deploy.go's use of the same repository call, which does gate
// authorization and DOES propagate -- see deploySecurityPolicy). On error the
// count is logged and left at zero, same observable value as before Phase
// 2G, just no longer silent.
func (q *routeQuery) populateRouteComputedFields(route *models.Route) {
	if route == nil {
		return
	}

	// Count client attachments
	count, err := q.assembler.countClientAttachments(route.ID)
	if err != nil {
		log.Printf("Failed to count client attachments for route %s: %v", route.ID, err)
	}
	route.ClientCount = count

	// Compute security status
	route.SecurityStatus = q.computeSecurityStatus(route)
}

// computeSecurityStatus computes the security status of a route
func (q *routeQuery) computeSecurityStatus(route *models.Route) models.SecurityStatus {
	// General mode: check if any security feature is configured in the security policy
	if route.SecurityMode == models.SecurityModeGeneral {
		policy, err := q.securityPolicyRepo.GetByRouteID(route.ID)
		if err != nil || policy == nil {
			return models.SecurityStatusNone
		}
		// Any auth feature configured = protected
		if policy.Config.Authorization != nil || policy.Config.APIKeyAuth != nil ||
			policy.Config.JWT != nil || policy.Config.OIDC != nil {
			return models.SecurityStatusProtected
		}
		// Only CORS is not really "protected"
		if policy.Config.CORS != nil {
			return models.SecurityStatusNone
		}
		return models.SecurityStatusNone
	}

	// Client mode: existing logic
	if route.ClientCount == 0 {
		return models.SecurityStatusNone
	}

	// Clients are attached, check if default policy is secure
	switch route.Config.DefaultTrafficPolicy {
	case models.DefaultTrafficPolicyDeny:
		return models.SecurityStatusProtected
	case models.DefaultTrafficPolicyRequireIPAllowlist:
		if len(route.Config.DefaultAllowedCIDRs) > 0 {
			return models.SecurityStatusProtected
		}
		// No CIDRs configured but policy requires IP allowlist - still protected (denies all)
		return models.SecurityStatusProtected
	case models.DefaultTrafficPolicyAllowAll, "":
		// Clients attached but default allows all - warning
		return models.SecurityStatusWarning
	default:
		return models.SecurityStatusWarning
	}
}

// GetSecurityPolicy gets the security policy for a route
func (q *routeQuery) GetSecurityPolicy(routeID uuid.UUID) (*models.SecurityPolicy, error) {
	policy, err := q.securityPolicyRepo.GetByRouteID(routeID)
	if err != nil {
		// Not found is not an error, just return nil
		return nil, nil
	}
	return policy, nil
}

// GetBackendTrafficPolicy gets the backend traffic policy for a route
func (q *routeQuery) GetBackendTrafficPolicy(routeID uuid.UUID) (*models.BackendTrafficPolicy, error) {
	policy, err := q.backendTrafficPolicyRepo.GetByRouteID(routeID)
	if err != nil {
		// Not found is not an error, just return nil
		return nil, nil
	}
	return policy, nil
}

// GetEnvoyExtensionPolicy gets the envoy extension policy for a route
func (q *routeQuery) GetEnvoyExtensionPolicy(routeID uuid.UUID) (*models.EnvoyExtensionPolicy, error) {
	policy, err := q.envoyExtensionPolicyRepo.GetByRouteID(routeID)
	if err != nil {
		// Not found is not an error, just return nil
		return nil, nil
	}
	if module := dynamicModuleOf(policy); module != nil {
		policy.DynamicModuleStopped = q.modules.Stopped(q.templateOf(routeID), module)
	}
	return policy, nil
}

// templateOf returns the gateway template of the route's domain, or nil when it
// has none or can't be read.
func (q *routeQuery) templateOf(routeID uuid.UUID) *uuid.UUID {
	route, err := q.routeRepo.GetByID(routeID)
	if err != nil || route == nil || route.DomainID == nil {
		return nil
	}
	domain, err := q.domainRepo.GetByID(*route.DomainID)
	if err != nil || domain == nil {
		return nil
	}
	return domain.DomainTemplateID
}

// GetWafPolicy gets the WAF policy for a route
func (q *routeQuery) GetWafPolicy(routeID uuid.UUID) (*models.WafPolicy, error) {
	return q.wafPolicyRepo.GetByRouteID(routeID)
}

// ErrRouteNotFound is returned when a route does not exist, or is not owned by
// the stream it was looked up under.
var ErrRouteNotFound = errors.New("route not found")

// streamInProject loads a stream and requires it to belong to projectID; a
// missing stream and one in another project are both ErrStreamNotFound.
func (q *routeQuery) streamInProject(projectID, streamID uuid.UUID) (*models.Stream, error) {
	stream, err := q.streams.GetByID(streamID)
	if err != nil || stream == nil || stream.ProjectID != projectID {
		return nil, ErrStreamNotFound
	}
	return stream, nil
}

// ListByStreamID lists the L4 routes of a stream
func (q *routeQuery) ListByStreamID(projectID, streamID uuid.UUID, page, limit int, teamID *uuid.UUID, status string) ([]models.Route, int64, error) {
	if _, err := q.streamInProject(projectID, streamID); err != nil {
		return nil, 0, err
	}
	return q.routeRepo.ListByStreamID(streamID, page, limit, teamID, status)
}

// GetForStream gets a route by ID, requiring it to be an L4 route of streamID
// (and the stream of projectID).
func (q *routeQuery) GetForStream(projectID, streamID, routeID uuid.UUID) (*models.Route, error) {
	if _, err := q.streamInProject(projectID, streamID); err != nil {
		return nil, err
	}
	route, err := q.GetByID(routeID)
	if err != nil || route == nil || route.StreamID == nil || *route.StreamID != streamID {
		return nil, ErrRouteNotFound
	}
	return route, nil
}

// ListByDomainID lists routes for a domain
func (q *routeQuery) ListByDomainID(domainID uuid.UUID, page, limit int, teamID *uuid.UUID, status string, search string, searchField string, labels map[string]string) ([]models.Route, int64, error) {
	routes, total, err := q.routeRepo.ListByDomainID(domainID, page, limit, teamID, status, search, searchField, labels)
	if err != nil {
		return nil, 0, err
	}

	// Populate computed fields for each route
	for i := range routes {
		q.populateRouteComputedFields(&routes[i])
	}

	return routes, total, nil
}

// ListByProjectID returns routes across all domains in a project, optionally
// filtered by backend service+namespace. Pure pass-through to the repository
// followed by population of computed fields; permission and visibility checks
// are the caller's responsibility (the handler enforces them).
func (q *routeQuery) ListByProjectID(projectID uuid.UUID, page, limit int, filters RouteListFilters) ([]models.Route, int64, error) {
	routes, total, err := q.routeRepo.ListByProjectID(projectID, page, limit, filters)
	if err != nil {
		return nil, 0, err
	}
	for i := range routes {
		q.populateRouteComputedFields(&routes[i])
	}
	return routes, total, nil
}
