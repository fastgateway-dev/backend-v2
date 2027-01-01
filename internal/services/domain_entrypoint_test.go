package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// gatewayWithAddresses builds a Gateway from (type, value) pairs. No pairs
// means no status at all.
func gatewayWithAddresses(pairs ...[2]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
	if len(pairs) == 0 {
		return obj
	}
	addrs := make([]interface{}, 0, len(pairs))
	for _, p := range pairs {
		addrs = append(addrs, map[string]interface{}{"type": p[0], "value": p[1]})
	}
	obj.Object["status"] = map[string]interface{}{"addresses": addrs}
	return obj
}

func TestDomainEntrypoint(t *testing.T) {
	projectID, domainID, templateID := uuid.New(), uuid.New(), uuid.New()
	addr := func(value, kind, recordType string) services.DomainEntrypointAddress {
		return services.DomainEntrypointAddress{Value: value, Type: kind, RecordType: recordType}
	}
	none := []services.DomainEntrypointAddress{}
	notFound := k8serrors.NewNotFound(schema.GroupResource{Group: "gateway.networking.k8s.io", Resource: "gateways"}, "gw")

	cases := []struct {
		name     string
		mutate   func(*models.Domain)
		merged   bool
		gateway  *unstructured.Unstructured
		gwErr    error
		noRead   bool // GetGateway must not be called
		ready    bool
		addrs    []services.DomainEntrypointAddress
		wantMode string
	}{
		{name: "empty gateway name", mutate: func(d *models.Domain) { d.K8sGatewayName = "" }, noRead: true, addrs: none, wantMode: "dedicated"},
		{name: "gateway not found", gwErr: notFound, addrs: none, wantMode: "dedicated"},
		{name: "no status addresses", gateway: gatewayWithAddresses(), addrs: none, wantMode: "dedicated"},
		{name: "ipv4", gateway: gatewayWithAddresses([2]string{"IPAddress", "203.0.113.7"}), ready: true,
			addrs: []services.DomainEntrypointAddress{addr("203.0.113.7", "ip", "A")}, wantMode: "dedicated"},
		{name: "ipv6", gateway: gatewayWithAddresses([2]string{"IPAddress", "2001:db8::1"}), ready: true,
			addrs: []services.DomainEntrypointAddress{addr("2001:db8::1", "ip", "AAAA")}, wantMode: "dedicated"},
		{name: "hostname", gateway: gatewayWithAddresses([2]string{"Hostname", "lb.example.com"}), ready: true,
			addrs: []services.DomainEntrypointAddress{addr("lb.example.com", "hostname", "CNAME")}, wantMode: "dedicated"},
		{name: "ipv4 and ipv6 keep status order", gateway: gatewayWithAddresses([2]string{"IPAddress", "2001:db8::1"}, [2]string{"IPAddress", "203.0.113.7"}), ready: true,
			addrs: []services.DomainEntrypointAddress{addr("2001:db8::1", "ip", "AAAA"), addr("203.0.113.7", "ip", "A")}, wantMode: "dedicated"},
		{name: "named address only", gateway: gatewayWithAddresses([2]string{"NamedAddress", "my-address"}), addrs: none, wantMode: "dedicated"},
		{name: "merged template", merged: true, gateway: gatewayWithAddresses(), addrs: none, wantMode: "shared"},
		{name: "nil template id", mutate: func(d *models.Domain) { d.DomainTemplateID = nil }, gateway: gatewayWithAddresses(), addrs: none, wantMode: "dedicated"},
		{name: "error status with an address", mutate: func(d *models.Domain) {
			d.Status, d.StatusMessage = models.DomainStatusError, "listener conflict"
		}, gateway: gatewayWithAddresses([2]string{"IPAddress", "203.0.113.7"}), ready: true,
			addrs: []services.DomainEntrypointAddress{addr("203.0.113.7", "ip", "A")}, wantMode: "dedicated"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tid := templateID
			domain := &models.Domain{ID: domainID, ProjectID: projectID, DomainTemplateID: &tid,
				Hostname: "api.example.com", Namespace: "team-a", K8sGatewayName: "gw", Status: models.DomainStatusActive}
			if tc.mutate != nil {
				tc.mutate(domain)
			}
			domains := mocks.NewMockDomainEntrypointDomainReader(t)
			domains.EXPECT().GetByID(domainID).Return(domain, nil)
			templates := mocks.NewMockStreamTemplateReader(t)
			if domain.DomainTemplateID != nil {
				templates.EXPECT().GetByID(templateID).Return(&models.DomainTemplate{ID: templateID, MergeGateways: tc.merged}, nil)
			}
			gateways := mocks.NewMockGatewayStatusReader(t)
			if !tc.noRead {
				gateways.EXPECT().GetGateway(mock.Anything, projectID, "team-a", "gw").Return(tc.gateway, tc.gwErr)
			}
			svc := services.NewDomainEntrypointService(services.DomainEntrypointServiceDeps{Domains: domains, Templates: templates, Gateways: gateways})

			got, err := svc.Entrypoint(context.Background(), projectID, domainID)

			require.NoError(t, err)
			assert.Equal(t, &services.DomainEntrypoint{
				Hostname: "api.example.com", Ready: tc.ready, Addresses: tc.addrs, Mode: tc.wantMode,
				Status: domain.Status, StatusMessage: domain.StatusMessage,
			}, got)
			body, err := json.Marshal(got)
			require.NoError(t, err)
			assert.Contains(t, string(body), `"statusMessage"`)
			if !tc.ready {
				assert.Contains(t, string(body), `"addresses":[]`)
			}
		})
	}
}

func TestDomainEntrypoint_Errors(t *testing.T) {
	projectID, domainID, templateID := uuid.New(), uuid.New(), uuid.New()
	boom := errors.New("boom")
	domain := func(project uuid.UUID) *models.Domain {
		tid := templateID
		return &models.Domain{ID: domainID, ProjectID: project, DomainTemplateID: &tid, Namespace: "team-a", K8sGatewayName: "gw"}
	}

	cases := []struct {
		name        string
		domain      *models.Domain
		domainErr   error
		templateErr error
		gwErr       error
		want        []error
		notWant     []error
	}{
		{name: "domain not found", domainErr: gorm.ErrRecordNotFound, want: []error{services.ErrDomainNotFound}},
		{name: "domain of another project", domain: domain(uuid.New()), want: []error{services.ErrDomainNotFound}},
		{name: "domain read failure", domainErr: boom, want: []error{boom},
			notWant: []error{services.ErrDomainNotFound, services.ErrGatewayReadFailed}},
		// A missing template is a broken reference, not a missing domain.
		{name: "template read failure", domain: domain(projectID), templateErr: gorm.ErrRecordNotFound, want: []error{gorm.ErrRecordNotFound},
			notWant: []error{services.ErrDomainNotFound, services.ErrGatewayReadFailed}},
		{name: "gateway read failure", domain: domain(projectID), gwErr: boom, want: []error{services.ErrGatewayReadFailed}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			domains := mocks.NewMockDomainEntrypointDomainReader(t)
			domains.EXPECT().GetByID(domainID).Return(tc.domain, tc.domainErr)
			// The mocks fail the test on any call without an expectation.
			templates := mocks.NewMockStreamTemplateReader(t)
			gateways := mocks.NewMockGatewayStatusReader(t)
			if tc.templateErr != nil {
				templates.EXPECT().GetByID(templateID).Return(nil, tc.templateErr)
			}
			if tc.gwErr != nil {
				templates.EXPECT().GetByID(templateID).Return(&models.DomainTemplate{ID: templateID}, nil)
				gateways.EXPECT().GetGateway(mock.Anything, projectID, "team-a", "gw").Return(nil, tc.gwErr)
			}
			svc := services.NewDomainEntrypointService(services.DomainEntrypointServiceDeps{Domains: domains, Templates: templates, Gateways: gateways})

			got, err := svc.Entrypoint(context.Background(), projectID, domainID)

			assert.Nil(t, got)
			for _, target := range tc.want {
				assert.ErrorIs(t, err, target)
			}
			for _, target := range tc.notWant {
				assert.NotErrorIs(t, err, target)
			}
		})
	}
}

func TestNewDomainEntrypointService_RequiresEveryDependency(t *testing.T) {
	full := func() services.DomainEntrypointServiceDeps {
		return services.DomainEntrypointServiceDeps{
			Domains:   mocks.NewMockDomainEntrypointDomainReader(t),
			Templates: mocks.NewMockStreamTemplateReader(t),
			Gateways:  mocks.NewMockGatewayStatusReader(t),
		}
	}
	require.NotPanics(t, func() { services.NewDomainEntrypointService(full()) })
	for name, breakIt := range map[string]func(*services.DomainEntrypointServiceDeps){
		"Domains":   func(d *services.DomainEntrypointServiceDeps) { d.Domains = nil },
		"Templates": func(d *services.DomainEntrypointServiceDeps) { d.Templates = nil },
		"Gateways":  func(d *services.DomainEntrypointServiceDeps) { d.Gateways = nil },
	} {
		d := full()
		breakIt(&d)
		assert.PanicsWithValue(t, "services.NewDomainEntrypointService: missing required dependency: "+name,
			func() { services.NewDomainEntrypointService(d) })
	}
}
