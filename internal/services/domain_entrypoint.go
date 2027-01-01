// DomainEntrypointService: the read-only view of where a domain's traffic
// must be pointed - its hostname, the addresses its Gateway has been
// assigned, and the DNS record type each one needs.
//
// Nothing here writes or applies anything.

package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
)

// ErrGatewayReadFailed means the cluster could not be asked for the domain's
// Gateway. A Gateway that does not exist is not this error.
var ErrGatewayReadFailed = errors.New("failed to read the domain's Gateway from the cluster")

// DomainEntrypointAddress is one address of the domain's Gateway and the DNS
// record that points at it.
type DomainEntrypointAddress struct {
	Value      string `json:"value"`
	Type       string `json:"type"`       // "ip" | "hostname"
	RecordType string `json:"recordType"` // "A" | "AAAA" | "CNAME"
}

// DomainEntrypoint is GET .../domains/:domainId/entrypoint. Ready means at
// least one address is assigned; it is independent of Status.
type DomainEntrypoint struct {
	Hostname      string                    `json:"hostname"`
	Ready         bool                      `json:"ready"`
	Addresses     []DomainEntrypointAddress `json:"addresses"`
	Mode          string                    `json:"mode"`
	Status        models.DomainStatus       `json:"status"`
	StatusMessage string                    `json:"statusMessage"`
}

// DomainEntrypointDomainReader is the slice of DomainRepository the domain
// entry point reads. *repository.DomainRepository satisfies it structurally.
type DomainEntrypointDomainReader interface {
	GetByID(id uuid.UUID) (*models.Domain, error)
}

// DomainEntrypointServiceDeps carries everything DomainEntrypointService
// needs. Every field is required.
type DomainEntrypointServiceDeps struct {
	Domains   DomainEntrypointDomainReader
	Templates StreamTemplateReader
	Gateways  GatewayStatusReader
}

// DomainEntrypointService builds the read-only domain entry point view.
type DomainEntrypointService struct {
	domains   DomainEntrypointDomainReader
	templates StreamTemplateReader
	gateways  GatewayStatusReader
}

// NewDomainEntrypointService builds a DomainEntrypointService. It panics if a
// dependency is missing, like NewStreamViewService.
func NewDomainEntrypointService(deps DomainEntrypointServiceDeps) *DomainEntrypointService {
	var missing []string
	if deps.Domains == nil {
		missing = append(missing, "Domains")
	}
	if deps.Templates == nil {
		missing = append(missing, "Templates")
	}
	if deps.Gateways == nil {
		missing = append(missing, "Gateways")
	}
	if len(missing) > 0 {
		panic("services.NewDomainEntrypointService: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &DomainEntrypointService{domains: deps.Domains, templates: deps.Templates, gateways: deps.Gateways}
}

// Entrypoint describes the entry point of a domain in the project. A missing
// domain, or one in another project, is ErrDomainNotFound. A failed Gateway
// read is ErrGatewayReadFailed; a Gateway that does not exist yet, or has no
// address yet, is a result that is not ready.
func (s *DomainEntrypointService) Entrypoint(ctx context.Context, projectID, domainID uuid.UUID) (*DomainEntrypoint, error) {
	domain, err := s.domains.GetByID(domainID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDomainNotFound
		}
		return nil, fmt.Errorf("failed to load domain: %w", err)
	}
	if domain.ProjectID != projectID {
		return nil, ErrDomainNotFound
	}

	ep := &DomainEntrypoint{
		Hostname:      domain.Hostname,
		Addresses:     []DomainEntrypointAddress{},
		Mode:          EntrypointModeDedicated,
		Status:        domain.Status,
		StatusMessage: domain.StatusMessage,
	}
	if domain.DomainTemplateID != nil {
		tmpl, err := s.templates.GetByID(*domain.DomainTemplateID)
		if err != nil {
			return nil, fmt.Errorf("failed to load gateway template: %w", err)
		}
		ep.Mode = entrypointMode(tmpl)
	}
	if domain.K8sGatewayName == "" {
		return ep, nil // not deployed yet: it has no Gateway to read
	}

	obj, err := s.gateways.GetGateway(ctx, domain.ProjectID, domain.Namespace, domain.K8sGatewayName)
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return ep, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrGatewayReadFailed, err)
	}
	for _, addr := range resolveGatewayAddresses(obj) {
		recordType, err := recordTypeForAddress(addr, "")
		if err != nil {
			return nil, err
		}
		ep.Addresses = append(ep.Addresses, DomainEntrypointAddress{Value: addr.Value, Type: addr.Kind, RecordType: string(recordType)})
	}
	ep.Ready = len(ep.Addresses) > 0
	return ep, nil
}
