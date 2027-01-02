package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrWafRequestBodyHTTPOnly rejects request body checks on a gRPC route: the
// WAF waits for the whole body, so a streaming call would hang.
var ErrWafRequestBodyHTTPOnly = errors.New("is only available on HTTP routes")

// fillWafRequestBody rejects wafPolicy.inspectRequestBody where it can't work
// and fills in one that was left out: a new WAF reads request bodies if the
// route and the cluster allow it, and an existing one keeps what it has, so an
// old route doesn't start to block requests by surprise. routeID is nil on
// create.
func fillWafRequestBody(caps l4VersionResolver, repo repository.WafPolicyRepositoryInterface, projectID uuid.UUID, routeID *uuid.UUID, protocol models.RouteProtocol, waf *routeplan.WafPolicyInput) error {
	if waf == nil {
		return nil
	}
	var stored *models.WafPolicy
	if routeID != nil {
		policy, err := repo.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			stored = policy
		}
	}
	isHTTP := routeplan.GetRouteKind(protocol) == routeplan.GetRouteKind(models.RouteProtocolHTTP)

	if waf.InspectRequestBody == nil {
		if stored != nil {
			waf.InspectRequestBody = stored.Config.InspectRequestBody
		} else if isHTTP && caps != nil && caps.Has(context.Background(), projectID, capabilities.CapWAFRequestBody) {
			on := true
			waf.InspectRequestBody = &on
		}
		return nil
	}
	if !*waf.InspectRequestBody {
		return nil
	}
	if !isHTTP {
		return fmt.Errorf("wafPolicy.inspectRequestBody %w", ErrWafRequestBodyHTTPOnly)
	}
	return checkGates(context.Background(), caps, projectID, []gatedValue{{
		Capability: capabilities.CapWAFRequestBody,
		Field:      "wafPolicy.inspectRequestBody",
		Set:        true,
		Changed:    stored == nil || !stored.Config.InspectsRequestBody(),
	}})
}
