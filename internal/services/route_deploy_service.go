package services

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/cleanup"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/routestate"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// l4VersionResolver answers whether the project's cluster takes the v1 L4
// route types. *CapabilityService satisfies it.
type l4VersionResolver interface {
	Has(ctx context.Context, projectID uuid.UUID, name string) bool
}

// l4RouteGVR picks the TCPRoute/UDPRoute GVR for the protocol: the v1 GVR when
// useV1, else the v1alpha2 GVR.
func l4RouteGVR(protocol models.RouteProtocol, useV1 bool) schema.GroupVersionResource {
	switch protocol {
	case models.RouteProtocolTCP:
		if useV1 {
			return kubernetes.TCPRouteGVRV1
		}
		return kubernetes.TCPRouteGVR
	case models.RouteProtocolUDP:
		if useV1 {
			return kubernetes.UDPRouteGVRV1
		}
		return kubernetes.UDPRouteGVR
	}
	return schema.GroupVersionResource{}
}

// referenceGrantEnsurer supplies ensureReferenceGrantsForDomain, called by
// Deploy but currently defined elsewhere.
type referenceGrantEnsurer interface {
	ensureReferenceGrantsForDomain(ctx context.Context, route *models.Route, domain *models.Domain)
}

type routeDeploy struct {
	routeRepo                repository.RouteRepositoryInterface
	approvalRepo             repository.UnifiedApprovalRepositoryInterface
	domainRepo               repository.DomainRepositoryInterface
	securityPolicyRepo       repository.SecurityPolicyRepositoryInterface
	backendTrafficPolicyRepo repository.BackendTrafficPolicyRepositoryInterface
	envoyExtensionPolicyRepo repository.EnvoyExtensionPolicyRepositoryInterface
	wafPolicyRepo            repository.WafPolicyRepositoryInterface
	clientAttachmentRepo     repository.ClientAttachmentRepositoryInterface

	streams          StreamReader
	k8sL4Routes      L4RouteApplier
	k8sRoutes        RouteApplier
	k8sPolicies      PolicyApplier
	k8sBackends      BackendApplier
	k8sBackendReaper RouteBackendReaper
	k8sSecrets       SecretWriter
	k8sAPIKeys       APIKeySecretApplier
	domains          ClientTrafficPolicyEnsurer
	routeVersions    RouteVersionRecorder
	capabilities     l4VersionResolver

	state *routestate.Machine

	assembler *routeAssembler
	write     referenceGrantEnsurer
}

// Deploy deploys an approved route to Kubernetes
// This can only be called by the route owner team
func (d *routeDeploy) Deploy(id uuid.UUID, deployedBy uuid.UUID) (*models.Route, error) {
	route, err := d.routeRepo.GetByID(id)
	if err != nil {
		return nil, err
	}

	// Check if route is in a deployable state
	if route.Status != models.RouteStatusApproved && route.Status != models.RouteStatusPendingDeploy {
		return nil, errors.New("route is not approved for deployment")
	}

	// Get the latest approved approval request to determine action
	// For pending_deploy (triggered by client IP changes), there may not be a new approval;
	// in that case, treat it as an update deploy
	approval, err := d.approvalRepo.GetLatestApprovedByEntityID(models.ApprovalEntityRoute, id)
	if err != nil && route.Status == models.RouteStatusPendingDeploy {
		// No new route approval but route needs redeployment (e.g., client IP changes)
		// Create a synthetic "update" action
		approval = &models.Approval{
			Action: models.ApprovalActionUpdate,
		}
	} else if err != nil {
		return nil, errors.New("no approved request found for this route")
	}

	ctx := context.Background()

	// L4 (TCP/UDP) routes belong to a Stream, not a Domain: DomainID is nil, so
	// this dispatch MUST stay ahead of the *route.DomainID dereference below
	// and of every other Domain-only step (ReferenceGrants, SecurityPolicy,
	// API-key routes, ...), none of which apply to L4.
	if route.IsL4() {
		return d.deployL4(ctx, route, approval, deployedBy)
	}

	domain, err := d.domainRepo.GetByID(*route.DomainID)
	if err != nil {
		return nil, err
	}

	// Safety net: ensure ReferenceGrants include this domain's namespace
	if domain.Namespace != kubernetes.FastGatewayNamespace {
		d.write.ensureReferenceGrantsForDomain(ctx, route, domain)
	}

	// Apply changes to Kubernetes based on the approval action
	switch approval.Action {
	case models.ApprovalActionCreate:
		// Create Backend CRDs (for external backends or when failover is enabled)
		if err := d.deployBackends(ctx, route, domain); err != nil {
			log.Printf("Failed to create Backend CRDs in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to create Backend CRDs in Kubernetes: %w", err)
		}

		// Create HTTPRouteFilter and ConfigMap for direct response routes (must be created before HTTPRoute)
		if err := d.deployDirectResponse(ctx, route, domain); err != nil {
			log.Printf("Failed to create HTTPRouteFilter/ConfigMap in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to create HTTPRouteFilter/ConfigMap in Kubernetes: %w", err)
		}

		// Apply the SecurityPolicy BEFORE the route: a route serves traffic as
		// soon as it exists, so it must never be live without its IP
		// allowlist, JWT, API key or OIDC protection. Envoy Gateway attaches
		// the policy once its target route appears.
		if err := d.deploySecurityPolicy(ctx, route, domain, securityPolicyApply); err != nil {
			log.Printf("Failed to create SecurityPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to create SecurityPolicy in Kubernetes: %w", err)
		}

		// Create route in Kubernetes (HTTPRoute or GRPCRoute based on protocol)
		if route.Protocol == models.RouteProtocolGRPC {
			grpcRouteConfig := d.assembler.buildGRPCRouteConfig(route, domain)
			if err := d.k8sRoutes.CreateGRPCRoute(ctx, domain.ProjectID, grpcRouteConfig); err != nil {
				log.Printf("Failed to create GRPCRoute in Kubernetes: %v", err)
				return nil, fmt.Errorf("failed to create GRPCRoute in Kubernetes: %w", err)
			}
		} else {
			httpRouteConfig := d.assembler.buildHTTPRouteConfig(route, domain)
			if err := d.k8sRoutes.CreateHTTPRoute(ctx, domain.ProjectID, httpRouteConfig); err != nil {
				log.Printf("Failed to create HTTPRoute in Kubernetes: %v", err)
				return nil, fmt.Errorf("failed to create HTTPRoute in Kubernetes: %w", err)
			}
		}

		// Remove a SecurityPolicy the route no longer has, only now that the
		// route itself no longer expects it.
		if err := d.deploySecurityPolicy(ctx, route, domain, securityPolicyRemove); err != nil {
			log.Printf("Failed to remove SecurityPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to remove SecurityPolicy in Kubernetes: %w", err)
		}

		// Deploy per-client routes only in client mode
		if route.SecurityMode == models.SecurityModeClient {
			// Deploy API key HTTPRoutes for clients with API key auth
			if err := d.deployAPIKeyClients(ctx, route, domain); err != nil {
				log.Printf("Failed to deploy API key HTTPRoutes: %v", err)
				return nil, fmt.Errorf("failed to deploy API key HTTPRoutes: %w", err)
			}

			// Clean up stale API key routes (in case route was modified before first deploy)
			if err := d.cleanupStaleAPIKeyRoutes(ctx, route, domain); err != nil {
				log.Printf("Failed to clean up stale API key routes: %v", err)
				// Non-fatal
			}
		}

		// Create BackendTrafficPolicy if configured (Envoy Gateway extension)
		if err := d.deployBackendTrafficPolicy(ctx, route, domain); err != nil {
			log.Printf("Failed to create BackendTrafficPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to create BackendTrafficPolicy in Kubernetes: %w", err)
		}

		// Create EnvoyExtensionPolicy if configured (Envoy Gateway extension - Lua/Wasm)
		if err := d.deployEnvoyExtensionPolicy(ctx, route, domain); err != nil {
			log.Printf("Failed to create EnvoyExtensionPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to create EnvoyExtensionPolicy in Kubernetes: %w", err)
		}

		// Update client attachment statuses: approved → active
		d.updateClientAttachmentStatuses(route.ID)

		// route.Status moves to active after the switch, through the state
		// machine — see the transition below.

	case models.ApprovalActionUpdate:
		// Update Backend CRDs (for external backends or when failover is enabled)
		if err := d.deployBackends(ctx, route, domain); err != nil {
			log.Printf("Failed to update Backend CRDs in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to update Backend CRDs in Kubernetes: %w", err)
		}
		// Clean up stale Backend CRDs that are no longer in the config
		if err := d.cleanupStaleBackends(ctx, route, domain); err != nil {
			log.Printf("Failed to clean up stale Backend CRDs: %v", err)
			// Non-fatal: stale backends won't affect routing
		}

		// Update HTTPRouteFilter and ConfigMap for direct response routes (must be updated before HTTPRoute)
		if err := d.deployDirectResponse(ctx, route, domain); err != nil {
			log.Printf("Failed to update HTTPRouteFilter/ConfigMap in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to update HTTPRouteFilter/ConfigMap in Kubernetes: %w", err)
		}

		// Apply the SecurityPolicy BEFORE the route: a route serves traffic as
		// soon as it exists, so it must never be live without its IP
		// allowlist, JWT, API key or OIDC protection. Envoy Gateway attaches
		// the policy once its target route appears.
		if err := d.deploySecurityPolicy(ctx, route, domain, securityPolicyApply); err != nil {
			log.Printf("Failed to update SecurityPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to update SecurityPolicy in Kubernetes: %w", err)
		}

		// Update route in Kubernetes (HTTPRoute or GRPCRoute based on protocol)
		if route.Protocol == models.RouteProtocolGRPC {
			grpcRouteConfig := d.assembler.buildGRPCRouteConfig(route, domain)
			if err := d.k8sRoutes.UpdateGRPCRoute(ctx, domain.ProjectID, grpcRouteConfig); err != nil {
				log.Printf("Failed to update GRPCRoute in Kubernetes: %v", err)
				return nil, fmt.Errorf("failed to update GRPCRoute in Kubernetes: %w", err)
			}
		} else {
			httpRouteConfig := d.assembler.buildHTTPRouteConfig(route, domain)
			if err := d.k8sRoutes.UpdateHTTPRoute(ctx, domain.ProjectID, httpRouteConfig); err != nil {
				log.Printf("Failed to update HTTPRoute in Kubernetes: %v", err)
				return nil, fmt.Errorf("failed to update HTTPRoute in Kubernetes: %w", err)
			}
		}

		// Remove a SecurityPolicy the route no longer has, only now that the
		// route itself no longer expects it.
		if err := d.deploySecurityPolicy(ctx, route, domain, securityPolicyRemove); err != nil {
			log.Printf("Failed to remove SecurityPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to remove SecurityPolicy in Kubernetes: %w", err)
		}

		// Deploy per-client routes only in client mode
		if route.SecurityMode == models.SecurityModeClient {
			// Deploy API key HTTPRoutes for clients with API key auth
			if err := d.deployAPIKeyClients(ctx, route, domain); err != nil {
				log.Printf("Failed to deploy API key HTTPRoutes: %v", err)
				return nil, fmt.Errorf("failed to deploy API key HTTPRoutes: %w", err)
			}

			// Clean up stale API key routes (detached clients or clients that changed from API key to IP-only)
			if err := d.cleanupStaleAPIKeyRoutes(ctx, route, domain); err != nil {
				log.Printf("Failed to clean up stale API key routes: %v", err)
				// Non-fatal: stale routes won't break new routing but may allow old API keys
			}
		}

		// Update BackendTrafficPolicy if configured (Envoy Gateway extension)
		if err := d.deployBackendTrafficPolicy(ctx, route, domain); err != nil {
			log.Printf("Failed to update BackendTrafficPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to update BackendTrafficPolicy in Kubernetes: %w", err)
		}

		// Update EnvoyExtensionPolicy if configured (Envoy Gateway extension - Lua/Wasm)
		if err := d.deployEnvoyExtensionPolicy(ctx, route, domain); err != nil {
			log.Printf("Failed to update EnvoyExtensionPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to update EnvoyExtensionPolicy in Kubernetes: %w", err)
		}

		// Update client attachment statuses: approved → active, pending_detach (approved) → removed
		d.updateClientAttachmentStatuses(route.ID)

		// route.Status moves to active after the switch, through the state
		// machine — see the transition below.

	case models.ApprovalActionDelete:
		// The route itself goes first. While it exists it still serves
		// traffic, so its SecurityPolicy (auth, IP allowlist, CORS) and its
		// other policies must outlive it: deleting a policy first and then
		// failing on the route would leave the route live and unprotected.
		// A failure here stops the delete with nothing else touched.
		if route.Protocol == models.RouteProtocolGRPC {
			if err := d.k8sRoutes.DeleteGRPCRoute(ctx, domain.ProjectID, domain.Namespace, route.K8sRouteName); err != nil {
				log.Printf("Failed to delete GRPCRoute from Kubernetes: %v", err)
				return nil, fmt.Errorf("%w: failed to delete GRPCRoute from Kubernetes: %w", ErrClusterCleanup, err)
			}
		} else {
			if err := d.k8sRoutes.DeleteHTTPRoute(ctx, domain.ProjectID, domain.Namespace, route.K8sRouteName); err != nil {
				log.Printf("Failed to delete HTTPRoute from Kubernetes: %v", err)
				return nil, fmt.Errorf("%w: failed to delete HTTPRoute from Kubernetes: %w", ErrClusterCleanup, err)
			}
		}

		// The rest is independent: run every step, then keep the row if any
		// failed. Deleting the row is what forgets these objects, so it may
		// only happen once they are gone; until then the route stays
		// approved and Deploy retries the delete (each step treats NotFound
		// as done).
		var steps cleanup.Errors
		steps.Add("per-client routes", d.deleteAPIKeyRoutes(ctx, route, domain))
		steps.Add("BackendTrafficPolicy", d.deleteBackendTrafficPolicy(ctx, route, domain))
		steps.Add("EnvoyExtensionPolicy", d.deleteEnvoyExtensionPolicy(ctx, route, domain))
		steps.Add("SecurityPolicy", d.deleteSecurityPolicy(ctx, route, domain))
		steps.Add("direct response", d.deleteDirectResponse(ctx, route, domain))
		steps.Add("Backends", d.deleteBackends(ctx, route, domain))
		if err := steps.Err(); err != nil {
			log.Printf("Route %s delete kept the row: %v", route.ID, err)
			return nil, err
		}

		// Delete all approvals for this route (no FK cascade on entity_id)
		if err := d.approvalRepo.DeleteByEntityID(models.ApprovalEntityRoute, route.ID); err != nil {
			log.Printf("Failed to delete approvals for route %s: %v", route.ID, err)
		}

		// Delete client attachment approvals before route deletion cascade-deletes attachments
		attachments, listErr := d.clientAttachmentRepo.ListByRouteID(route.ID)
		if listErr != nil {
			log.Printf("Failed to list attachments for approval cleanup on route %s: %v", route.ID, listErr)
		}
		for _, att := range attachments {
			if err := d.approvalRepo.DeleteByEntityID(models.ApprovalEntityClientAttachment, att.ID); err != nil {
				log.Printf("Failed to delete approvals for attachment %s: %v", att.ID, err)
			}
		}

		// Delete route from database (cascade-deletes attachments, security policies, etc.)
		if err := d.routeRepo.Delete(route.ID); err != nil {
			return nil, err
		}
		return route, nil
	}

	return d.finishDeploy(route, approval, deployedBy)
}

// finishDeploy is the tail shared by the HTTP/gRPC and L4 deploy paths for the
// create and update actions (delete returns earlier, after removing the row).
func (d *routeDeploy) finishDeploy(route *models.Route, approval *models.Approval, deployedBy uuid.UUID) (*models.Route, error) {
	// Only the create and update cases fall through to here; the delete case
	// returns above after removing the row. Both of them mean "the route is
	// now live in Kubernetes", which is exactly the active transition.
	//
	// This replaces the two assignments of active to route.Status that used to
	// sit inside the switch plus the unconditional routeRepo.Update that
	// followed it: routestate.Machine.To persists, so a second write here
	// would be redundant. Deploy's entry guard rejects anything that is not
	// approved or pending_deploy, so To is never on its no-op path and no
	// route field mutation can be dropped (Deploy mutates no other field).
	if err := d.state.To(models.SiteDeploy, route, models.RouteStatusActive,
		fmt.Sprintf("deploy succeeded (action %s)", approval.Action)); err != nil {
		return nil, err
	}

	// Create version snapshot after successful deploy.
	if err := d.routeVersions.CreateVersion(route, approval, deployedBy); err != nil {
		log.Printf("Failed to create route version: %v", err)
		// Non-fatal: deploy succeeded, version tracking is best-effort
	}

	return route, nil
}

// deployL4 deploys an approved L4 (TCP/UDP) route.
//
// It never writes the Stream's Gateway: the stream owns it and applies it from
// its port claims (StreamService.ApplyGateway), so the listener a route's
// sectionName points at already exists. Deploy only re-checks that the route's
// port is still claimed. The route row already holds the port and the unique
// index blocks a second row on it, so "still claimed" is the whole re-check.
// A delete needs no claim: the TCPRoute/UDPRoute goes away whatever the
// stream claims now.
func (d *routeDeploy) deployL4(ctx context.Context, route *models.Route, approval *models.Approval, deployedBy uuid.UUID) (*models.Route, error) {
	if route.StreamID == nil {
		return nil, fmt.Errorf("L4 route %s has no stream", route.ID)
	}
	stream, err := d.streams.GetByID(*route.StreamID)
	if err != nil {
		return nil, fmt.Errorf("failed to load stream for L4 route: %w", err)
	}

	switch approval.Action {
	case models.ApprovalActionCreate, models.ApprovalActionUpdate:
		transport := route.Transport()
		if !stream.Ports.Has(transport, route.Config.ListenerPort) {
			return nil, fmt.Errorf("%w: %s/%d is no longer claimed by stream %q",
				ErrPortNotClaimed, transport, route.Config.ListenerPort, stream.Name)
		}
	case models.ApprovalActionDelete:
		// Nothing to re-check; see above.
	default:
		return nil, fmt.Errorf("unsupported approval action %q for L4 route", approval.Action)
	}

	// A SecurityPolicy (client IP rules) is applied before the route it
	// targets, so the route is never live without its rules: a target that
	// does not exist yet is accepted, and Envoy Gateway attaches the policy
	// when it appears. A route without rules has its policy removed only
	// after the route is applied (below).
	hasIPRules := routeplan.BuildL4SecurityPolicyConfig(route, stream) != nil
	if approval.Action != models.ApprovalActionDelete && hasIPRules {
		if err := d.applyL4SecurityPolicy(ctx, route, stream); err != nil {
			log.Printf("Failed to apply SecurityPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to apply SecurityPolicy in Kubernetes: %w", err)
		}
	}

	switch approval.Action {
	case models.ApprovalActionCreate:
		err = d.applyL4Route(ctx, route, stream, true)
	case models.ApprovalActionUpdate:
		err = d.applyL4Route(ctx, route, stream, false)
	case models.ApprovalActionDelete:
		// The route goes first, as on the HTTP path: its
		// BackendTrafficPolicy must outlive it. Either failure keeps the row
		// so Deploy can retry; removing it would forget the objects left.
		if err = d.deleteL4Route(ctx, route, stream); err != nil {
			err = fmt.Errorf("%w: %w", ErrClusterCleanup, err)
		} else if btpErr := d.removeBackendTrafficPolicy(ctx, route, stream.ProjectID, stream.Namespace); btpErr != nil {
			log.Printf("Failed to delete BackendTrafficPolicy from Kubernetes: %v", btpErr)
			err = fmt.Errorf("%w: delete BackendTrafficPolicy: %w", ErrClusterCleanup, btpErr)
		} else if spErr := d.removeL4SecurityPolicy(ctx, route, stream); spErr != nil {
			log.Printf("Failed to delete SecurityPolicy from Kubernetes: %v", spErr)
			err = fmt.Errorf("%w: delete SecurityPolicy: %w", ErrClusterCleanup, spErr)
		}
	}
	if err != nil {
		return nil, err
	}

	// The BackendTrafficPolicy targets the TCPRoute/UDPRoute, so it is applied
	// once that route exists. The plan builder has already restricted its
	// fields to what the route's transport supports.
	if approval.Action != models.ApprovalActionDelete {
		if err := d.applyBackendTrafficPolicy(ctx, route, stream.ProjectID, stream.Namespace, stream.ID.String()); err != nil {
			log.Printf("Failed to apply BackendTrafficPolicy in Kubernetes: %v", err)
			return nil, fmt.Errorf("failed to apply BackendTrafficPolicy in Kubernetes: %w", err)
		}
		if !hasIPRules {
			if err := d.applyL4SecurityPolicy(ctx, route, stream); err != nil {
				log.Printf("Failed to delete SecurityPolicy from Kubernetes: %v", err)
				return nil, fmt.Errorf("failed to delete SecurityPolicy from Kubernetes: %w", err)
			}
		}
	}

	if approval.Action == models.ApprovalActionDelete {
		// Delete all approvals for this route (no FK cascade on entity_id)
		if err := d.approvalRepo.DeleteByEntityID(models.ApprovalEntityRoute, route.ID); err != nil {
			log.Printf("Failed to delete approvals for route %s: %v", route.ID, err)
		}
		if err := d.routeRepo.Delete(route.ID); err != nil {
			return nil, err
		}
		return route, nil
	}

	return d.finishDeploy(route, approval, deployedBy)
}

// applyL4Route creates (create=true) or updates the TCPRoute/UDPRoute.
func (d *routeDeploy) applyL4Route(ctx context.Context, route *models.Route, stream *models.Stream, create bool) error {
	verb := "update"
	if create {
		verb = "create"
	}
	useV1 := d.capabilities.Has(ctx, stream.ProjectID, capabilities.CapL4RouteV1)
	gvr := l4RouteGVR(route.Protocol, useV1)
	switch route.Protocol {
	case models.RouteProtocolTCP:
		cfg := d.assembler.buildTCPRouteConfig(route, stream)
		apply := d.k8sL4Routes.UpdateTCPRoute
		if create {
			apply = d.k8sL4Routes.CreateTCPRoute
		}
		if err := apply(ctx, stream.ProjectID, cfg, gvr); err != nil {
			log.Printf("Failed to %s TCPRoute in Kubernetes: %v", verb, err)
			return fmt.Errorf("failed to %s TCPRoute in Kubernetes: %w", verb, err)
		}
	case models.RouteProtocolUDP:
		cfg := d.assembler.buildUDPRouteConfig(route, stream)
		apply := d.k8sL4Routes.UpdateUDPRoute
		if create {
			apply = d.k8sL4Routes.CreateUDPRoute
		}
		if err := apply(ctx, stream.ProjectID, cfg, gvr); err != nil {
			log.Printf("Failed to %s UDPRoute in Kubernetes: %v", verb, err)
			return fmt.Errorf("failed to %s UDPRoute in Kubernetes: %w", verb, err)
		}
	default:
		return fmt.Errorf("unsupported L4 protocol %q", route.Protocol)
	}
	return nil
}

// deleteL4Route deletes the TCPRoute/UDPRoute from the stream's namespace.
func (d *routeDeploy) deleteL4Route(ctx context.Context, route *models.Route, stream *models.Stream) error {
	gvr := l4RouteGVR(route.Protocol, d.capabilities.Has(ctx, stream.ProjectID, capabilities.CapL4RouteV1))
	switch route.Protocol {
	case models.RouteProtocolTCP:
		if err := d.k8sL4Routes.DeleteTCPRoute(ctx, stream.ProjectID, stream.Namespace, route.K8sRouteName, gvr); err != nil {
			log.Printf("Failed to delete TCPRoute from Kubernetes: %v", err)
			return fmt.Errorf("failed to delete TCPRoute from Kubernetes: %w", err)
		}
	case models.RouteProtocolUDP:
		if err := d.k8sL4Routes.DeleteUDPRoute(ctx, stream.ProjectID, stream.Namespace, route.K8sRouteName, gvr); err != nil {
			log.Printf("Failed to delete UDPRoute from Kubernetes: %v", err)
			return fmt.Errorf("failed to delete UDPRoute from Kubernetes: %w", err)
		}
	default:
		return fmt.Errorf("unsupported L4 protocol %q", route.Protocol)
	}
	return nil
}
