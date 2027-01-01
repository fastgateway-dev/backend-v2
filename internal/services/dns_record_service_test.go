package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/fastgateway-dev/backend-v2/internal/dnsprovider"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
)

// This is an internal (package services) test so it can install a fake behind
// the dnsProviderLookup seam -- the real dnsprovider registry only holds
// live SDK-backed providers, so a unit test must substitute a fake client.
// mocks.* cannot be used here: internal/mocks imports internal/services, so a
// package-services test importing mocks would be an import cycle. Everything
// is therefore hand-rolled, mostly via interface embedding.

// --- fakeRecRepo -------------------------------------------------------------

type fakeRecRepo struct {
	rec         *models.DomainDNSRecord
	listResult  []models.DNSRecordListItem
	listErr     error
	listCalled  uuid.UUID
	claimExists bool
	claimErr    error
}

func (f *fakeRecRepo) HostnameClaimExists(hostname string, zoneID, excludeDomainID uuid.UUID) (bool, error) {
	return f.claimExists, f.claimErr
}

func (f *fakeRecRepo) Create(rec *models.DomainDNSRecord) error {
	rec.ID = uuid.New()
	f.rec = rec
	return nil
}

func (f *fakeRecRepo) GetByDomainID(domainID uuid.UUID) (*models.DomainDNSRecord, error) {
	if f.rec == nil || f.rec.DomainID != domainID {
		return nil, gorm.ErrRecordNotFound
	}
	return f.rec, nil
}

func (f *fakeRecRepo) Update(rec *models.DomainDNSRecord) error {
	f.rec = rec
	return nil
}

func (f *fakeRecRepo) DeleteByDomainID(domainID uuid.UUID) error {
	if f.rec != nil && f.rec.DomainID == domainID {
		f.rec = nil
	}
	return nil
}

func (f *fakeRecRepo) CountByZone(zoneID uuid.UUID) (int64, error) {
	if f.rec != nil && f.rec.HostedZoneID == zoneID {
		return 1, nil
	}
	return 0, nil
}

func (f *fakeRecRepo) ListByProjectID(projectID uuid.UUID) ([]models.DNSRecordListItem, error) {
	f.listCalled = projectID
	return f.listResult, f.listErr
}

var _ repository.DomainDNSRecordRepositoryInterface = (*fakeRecRepo)(nil)

// --- recDomainRepo / recZoneRepo (interface-embedding fakes) ----------------

type recDomainRepo struct {
	repository.DomainRepositoryInterface
	domain *models.Domain
	err    error
}

func (r *recDomainRepo) GetByID(uuid.UUID) (*models.Domain, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.domain, nil
}

type recZoneRepo struct {
	repository.DNSHostedZoneRepositoryInterface
	zone *models.DNSHostedZone
	err  error
}

func (r *recZoneRepo) GetByID(uuid.UUID) (*models.DNSHostedZone, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.zone, nil
}

// --- recGateways (GatewayStatusReader fake) ---------------------------------

// gatewayRead is one GetGateway call, recorded so tests can check which
// cluster, namespace and Gateway the service read.
type gatewayRead struct {
	projectID uuid.UUID
	namespace string
	name      string
}

type recGateways struct {
	addrValue string // "" => no load-balancer address yet
	addrType  string // "" => the entry carries no type
	getErr    error
	reads     []gatewayRead
}

func (g *recGateways) GetGateway(_ context.Context, projectID uuid.UUID, namespace, name string) (*unstructured.Unstructured, error) {
	g.reads = append(g.reads, gatewayRead{projectID: projectID, namespace: namespace, name: name})
	if g.getErr != nil {
		return nil, g.getErr
	}
	obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
	if g.addrValue != "" {
		addr := map[string]interface{}{"value": g.addrValue}
		if g.addrType != "" {
			addr["type"] = g.addrType
		}
		_ = unstructured.SetNestedSlice(obj.Object, []interface{}{addr}, "status", "addresses")
	}
	return obj, nil
}

// --- recCredReader ----------------------------------------------------------

type recCredReader struct {
	providerType string
	creds        map[string]string
	err          error
}

func (r recCredReader) DecryptedCredentials(uuid.UUID) (string, map[string]string, error) {
	if r.err != nil {
		return "", nil, r.err
	}
	return r.providerType, r.creds, nil
}

// --- recDNSClient / recDNSProvider (behind dnsProviderLookup) ---------------

type recDNSClient struct {
	getFound  bool
	getErr    error
	upsertErr error
	deleteErr error

	existsForName bool
	existsErr     error

	upsertCalls    int
	deleteCalls    int
	getCalls       int
	lastUpsert     dnsprovider.Record
	lastDeleteType string
}

func (c *recDNSClient) RecordExistsForName(_ context.Context, _, _ string) (bool, error) {
	return c.existsForName, c.existsErr
}

func (c *recDNSClient) FindZone(context.Context, string) (string, bool, error) {
	return "", false, nil
}

func (c *recDNSClient) GetRecord(_ context.Context, _, _, _ string) (dnsprovider.Record, bool, error) {
	c.getCalls++
	if c.getErr != nil {
		return dnsprovider.Record{}, false, c.getErr
	}
	return dnsprovider.Record{}, c.getFound, nil
}

func (c *recDNSClient) UpsertRecord(_ context.Context, _ string, r dnsprovider.Record) error {
	c.upsertCalls++
	c.lastUpsert = r
	return c.upsertErr
}

func (c *recDNSClient) DeleteRecord(_ context.Context, _, _, recordType string) error {
	c.deleteCalls++
	c.lastDeleteType = recordType
	return c.deleteErr
}

type recDNSProvider struct {
	client *recDNSClient
}

func (recDNSProvider) Type() string                     { return "faketest" }
func (recDNSProvider) RequiredFields() []string         { return nil }
func (recDNSProvider) Validate(map[string]string) error { return nil }
func (p recDNSProvider) NewClient(map[string]string) (dnsprovider.DNSClient, error) {
	return p.client, nil
}

// installFakeProvider swaps dnsProviderLookup so the given providerType
// resolves to a provider backed by client, restoring the original on cleanup.
func installFakeProvider(t *testing.T, providerType string, client *recDNSClient) {
	t.Helper()
	orig := dnsProviderLookup
	dnsProviderLookup = func(pt string) (dnsprovider.DNSProvider, bool) {
		if pt == providerType {
			return recDNSProvider{client: client}, true
		}
		return nil, false
	}
	t.Cleanup(func() { dnsProviderLookup = orig })
}

// --- harness -----------------------------------------------------------------

type recTestHarness struct {
	svc       *DNSRecordService
	domainID  uuid.UUID
	projectID uuid.UUID
	userID    uuid.UUID
	zoneID    uuid.UUID
	repo      *fakeRecRepo
	applier   *recGateways
	domain    *models.Domain
	client    *recDNSClient
}

// newRecHarness wires a DNSRecordService with: a domain "app.example.com" in
// hosted zone "example.com", a gateway address driven by addrValue, a
// credential reader returning providerType, and a fake DNS client installed
// behind dnsProviderLookup.
func newRecHarness(t *testing.T, hostname, zoneName, addrValue, providerType string, client *recDNSClient) *recTestHarness {
	t.Helper()
	installFakeProvider(t, providerType, client)

	// Shrink Enable's bounded-wait poll so pending-path tests don't sleep ~5s.
	origInterval := enablePollInterval
	enablePollInterval = 1 * time.Millisecond
	t.Cleanup(func() { enablePollInterval = origInterval })

	domainID := uuid.New()
	projectID := uuid.New()
	zoneID := uuid.New()
	credID := uuid.New()

	repo := &fakeRecRepo{}
	applier := &recGateways{addrValue: addrValue}
	domain := &models.Domain{
		ProjectID:      projectID,
		Hostname:       hostname,
		K8sGatewayName: "gw-" + domainID.String(),
		Namespace:      "team-a-gateways",
	}

	svc := NewDNSRecordService(DNSRecordServiceDeps{
		Repo:       repo,
		DomainRepo: &recDomainRepo{domain: domain},
		ZoneRepo: &recZoneRepo{zone: &models.DNSHostedZone{
			Name:                 zoneName,
			ProviderZoneID:       "zone123",
			ProviderCredentialID: credID,
		}},
		Creds:    recCredReader{providerType: providerType, creds: map[string]string{"token": "x"}},
		Gateways: applier,
	})

	return &recTestHarness{
		svc: svc, domainID: domainID, projectID: projectID, userID: uuid.New(), zoneID: zoneID,
		repo: repo, applier: applier, domain: domain, client: client,
	}
}

// --- tests -------------------------------------------------------------------

// The Gateway is read from the domain's own project cluster and namespace, not
// from the backend's cluster or a fixed namespace.
func TestEnable_ReadsGatewayFromDomainProjectAndNamespace(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.NotEmpty(t, h.applier.reads)
	for _, r := range h.applier.reads {
		assert.Equal(t, gatewayRead{projectID: h.projectID, namespace: "team-a-gateways", name: h.domain.K8sGatewayName}, r)
	}
}

// A domain whose Gateway has not been created yet stays pending and the
// cluster is not asked.
func TestEnable_NoGatewayNameIsPendingWithoutRead(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	h.domain.K8sGatewayName = ""
	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	assert.Equal(t, models.DNSRecordStatusPending, rec.Status)
	assert.Equal(t, "waiting for the gateway", rec.StatusMessage)
	assert.Empty(t, h.applier.reads)
}

func TestEnable_RequiresHostedZone(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{})
	require.ErrorIs(t, err, ErrNoHostedZone)
}

func TestEnable_InvalidRecordType_Errors(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID, RecordType: models.DNSRecordType("TXT")})
	require.ErrorIs(t, err, ErrInvalidRecordType)
	// Nothing persisted for the rejected input.
	_, err = h.svc.repo.GetByDomainID(h.domainID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestList_PassesProjectAndReturnsItems(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	h.repo.listResult = []models.DNSRecordListItem{
		{
			DomainDNSRecord: models.DomainDNSRecord{DomainID: h.domainID, RecordType: models.DNSRecordTypeA, Status: models.DNSRecordStatusReady},
			DomainHostname:  "app.example.com",
			ZoneName:        "example.com",
		},
	}

	got, err := h.svc.List(h.projectID)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "app.example.com", got[0].DomainHostname)
	assert.Equal(t, "example.com", got[0].ZoneName)
	// List is a pure read that scopes by project in the repo query.
	assert.Equal(t, h.projectID, h.repo.listCalled, "service must pass the project id to the repository")
}

func TestList_PropagatesRepoError(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	h.repo.listErr = errors.New("db down")
	_, err := h.svc.List(h.projectID)
	require.Error(t, err)
}

func TestEnable_AlreadyExists_Errors(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	_, err = h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.ErrorIs(t, err, ErrDNSRecordExists)
}

func TestEnable_NoGatewayAddress_PendingNoWrite(t *testing.T) {
	// addrValue "" => the gateway has no load-balancer address yet.
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "", "faketest", client)

	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusPending, rec.Status)
	require.Empty(t, rec.ResolvedTarget)
	require.Equal(t, 0, client.upsertCalls, "no provider write when the address is unresolved")
	require.Equal(t, 0, client.getCalls, "no clobber check when the address is unresolved")
}

func TestEnable_NamedAddressOnly_PendingNoWrite(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "my-lb", "faketest", client)
	h.applier.addrType = "NamedAddress"

	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusPending, rec.Status)
	require.Equal(t, "waiting for the gateway load-balancer address", rec.StatusMessage)
	require.Empty(t, rec.ResolvedTarget)
	require.Equal(t, 0, client.upsertCalls, "no provider write for a named address")
}

func TestEnable_ForeignRecord_ClobberError(t *testing.T) {
	// A record already exists at the provider on first write => clobber.
	client := &recDNSClient{getFound: true}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusError, rec.Status)
	require.Contains(t, rec.StatusMessage, "not managed by FastGateway")
	require.Equal(t, 1, client.getCalls)
	require.Equal(t, 0, client.upsertCalls, "clobber must not write")
	require.Empty(t, rec.ResolvedTarget)
}

func TestEnable_ApexCNAME_Error(t *testing.T) {
	// Hostname == zone apex and the gateway address is a hostname => CNAME at
	// apex, which is rejected.
	client := &recDNSClient{}
	h := newRecHarness(t, "example.com", "example.com", "lb.example.com", "faketest", client)

	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusError, rec.Status)
	require.Equal(t, ErrApexCNAME.Error(), rec.StatusMessage)
	require.Equal(t, 0, client.upsertCalls)
}

func TestEnable_HostedZoneMismatch_Error(t *testing.T) {
	// Hostname is not contained in the hosted zone: Enable's CheckCollision
	// pre-flight now rejects up-front rather than creating a record in error
	// status, so nothing is persisted and the provider is never touched.
	client := &recDNSClient{}
	h := newRecHarness(t, "app.other.com", "example.com", "203.0.113.5", "faketest", client)

	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.ErrorIs(t, err, ErrHostedZoneMismatch)
	require.Equal(t, 0, client.upsertCalls)
	_, gerr := h.svc.repo.GetByDomainID(h.domainID)
	require.ErrorIs(t, gerr, gorm.ErrRecordNotFound, "no record persisted on mismatch")
}

func TestEnable_WithAddress_UpsertsReady(t *testing.T) {
	client := &recDNSClient{} // getFound=false, no errors
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.Equal(t, "203.0.113.5", rec.ResolvedTarget)
	require.Equal(t, 1, client.upsertCalls, "ready path writes exactly once")
	require.Equal(t, "203.0.113.5", client.lastUpsert.Target)
	require.Equal(t, string(models.DNSRecordTypeA), client.lastUpsert.Type)
	require.Equal(t, "app.example.com", client.lastUpsert.Name)
}

func TestGet_ReadyUnchangedAddress_NoProviderCall(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, 1, client.upsertCalls)

	// Reading a ready record whose gateway address is unchanged must not call
	// the provider again.
	rec, err := h.svc.Get(h.domainID, h.projectID)
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.Equal(t, 1, client.upsertCalls, "no re-upsert on steady-state read")
	require.Equal(t, 1, client.getCalls, "no extra clobber check on steady-state read")
}

func TestGet_IPDrift_ReUpserts(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, 1, client.upsertCalls)

	// Gateway address changes => drift => re-upsert (clobber check skipped as
	// the record is already owned).
	h.applier.addrValue = "203.0.113.99"
	rec, err := h.svc.Get(h.domainID, h.projectID)
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.Equal(t, "203.0.113.99", rec.ResolvedTarget)
	require.Equal(t, 2, client.upsertCalls, "drift triggers a re-upsert")
	require.Equal(t, 1, client.getCalls, "owned record skips the clobber GetRecord")
}

func TestUpdate_ChangesSettings(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)

	ttl := 120
	got, err := h.svc.Update(h.domainID, h.projectID, DNSRecordInput{RecordType: models.DNSRecordTypeA, TTL: &ttl, Proxied: true})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordTypeA, got.RecordType)
	require.NotNil(t, got.TTL)
	require.Equal(t, 120, *got.TTL)
	require.True(t, got.Proxied)
}

func TestUpdate_InvalidRecordType_Errors(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	_, err = h.svc.Update(h.domainID, h.projectID, DNSRecordInput{RecordType: models.DNSRecordType("foo")})
	require.ErrorIs(t, err, ErrInvalidRecordType)
}

func TestReconcile_CloudflareProxied_ForcesAutoTTL(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "cloudflare", client)

	ttl := 300
	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID, Proxied: true, TTL: &ttl})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.True(t, client.lastUpsert.Proxied)
	require.Nil(t, client.lastUpsert.TTL, "cloudflare proxied coerces TTL to auto (nil)")
}

func TestReconcile_ProxiedNonCloudflare_Ignored(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	ttl := 300
	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID, Proxied: true, TTL: &ttl})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.False(t, client.lastUpsert.Proxied, "proxied is only honored for cloudflare")
	require.NotNil(t, client.lastUpsert.TTL)
	require.Equal(t, 300, *client.lastUpsert.TTL)
}

func TestDelete_NeverWritten_DeletesRowNoProviderCall(t *testing.T) {
	// ResolvedTarget == "" (never written) => delete the row, no provider call.
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "", "faketest", client)
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Empty(t, h.repo.rec.ResolvedTarget)

	require.NoError(t, h.svc.Delete(h.domainID, h.projectID))
	require.Nil(t, h.repo.rec, "row removed")
	require.Equal(t, 0, client.deleteCalls, "nothing to delete at the provider")
}

func TestDelete_ProviderFails_KeepsRow(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, "203.0.113.5", h.repo.rec.ResolvedTarget) // owned

	client.deleteErr = errors.New("provider boom")
	err = h.svc.Delete(h.domainID, h.projectID)
	require.Error(t, err)
	require.Equal(t, 1, client.deleteCalls)
	require.Equal(t, string(models.DNSRecordTypeA), client.lastDeleteType, "delete targets the resolved type")
	require.NotNil(t, h.repo.rec, "row kept on a real provider-delete failure")
}

func TestDelete_NotFound_DeletesRow(t *testing.T) {
	// Provider DeleteRecord returns nil when the record is absent, so Delete
	// removes the row.
	client := &recDNSClient{} // deleteErr nil
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, "203.0.113.5", h.repo.rec.ResolvedTarget)

	require.NoError(t, h.svc.Delete(h.domainID, h.projectID))
	require.Equal(t, 1, client.deleteCalls)
	require.Nil(t, h.repo.rec, "row deleted after a successful provider delete")
}

func TestDelete_AutoType_DeletesResolvedType(t *testing.T) {
	// Regression: the stored RecordType is the user input, which defaults to
	// "auto". reconcile resolves auto->A/AAAA/CNAME only locally and never
	// persists it, so Delete must recompute the effective type from
	// ResolvedTarget -- deleting by "auto" would match nothing and orphan the
	// live record.
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	// Empty/auto input type against an IPv4 gateway.
	rec, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, models.DNSRecordStatusReady, rec.Status)
	require.Equal(t, models.DNSRecordTypeAuto, rec.RecordType, "user intent stays auto (not mutated to A)")
	require.Equal(t, string(models.DNSRecordTypeA), client.lastUpsert.Type, "upsert wrote type A")

	require.NoError(t, h.svc.Delete(h.domainID, h.projectID))
	require.Equal(t, 1, client.deleteCalls)
	require.Equal(t, string(models.DNSRecordTypeA), client.lastDeleteType,
		"delete must target the resolved type A, not the stored auto")
	require.Nil(t, h.repo.rec, "row removed")
}

func TestDelete_NoRecord_NoOp(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	require.NoError(t, h.svc.Delete(h.domainID, h.projectID))
}

// --- cross-project ownership (final review Fix I1) --------------------------
//
// The handler authorizes the caller against the PATH project, but the service
// must still confirm the domain actually belongs to that project. Without the
// assertDomainInProject guard, a project-A admin could read, tamper with, or
// delete the live DNS record of a domain owned by project B by putting B's
// domainID in the URL. These tests pin the guard: the operation is rejected
// with ErrDomainNotFound and performs NO provider call and NO DB mutation.

// TestDelete_CrossProject_Rejected: a domain owned by project X, deleted under
// a different project Y, must be refused before any provider DeleteRecord or
// row delete. Without the guard, Delete would proceed to call the provider and
// delete the row (the record is owned -- ResolvedTarget is set), tearing down
// project X's live DNS record on behalf of an unrelated project.
func TestDelete_CrossProject_Rejected(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	// Enable under the owning project so the record is live and owned.
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.NoError(t, err)
	require.Equal(t, "203.0.113.5", h.repo.rec.ResolvedTarget) // owned
	require.NotNil(t, h.repo.rec)

	// A different project attempts the delete.
	otherProject := uuid.New()
	require.NotEqual(t, h.projectID, otherProject)
	err = h.svc.Delete(h.domainID, otherProject)

	require.ErrorIs(t, err, ErrDomainNotFound)
	require.Equal(t, 0, client.deleteCalls, "cross-project delete must not call the provider")
	require.NotNil(t, h.repo.rec, "cross-project delete must not remove the row")
	require.Equal(t, "203.0.113.5", h.repo.rec.ResolvedTarget)
}

// TestEnable_CrossProject_Rejected: enabling a DNS record for a domain that
// belongs to a different project must be refused before any row is created or
// provider write happens. Without the guard, Enable would create a
// DomainDNSRecord row and reconcile it against the provider for a domain the
// caller's project does not own.
func TestEnable_CrossProject_Rejected(t *testing.T) {
	client := &recDNSClient{}
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", client)

	otherProject := uuid.New()
	require.NotEqual(t, h.projectID, otherProject)
	rec, err := h.svc.Enable(h.domainID, otherProject, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})

	require.ErrorIs(t, err, ErrDomainNotFound)
	require.Nil(t, rec)
	require.Equal(t, 0, client.upsertCalls, "cross-project enable must not write at the provider")
	require.Nil(t, h.repo.rec, "cross-project enable must not create a row")
}

func TestCheckCollision(t *testing.T) {
	t.Run("containment mismatch", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
		err := h.svc.CheckCollision("app.other.org", h.zoneID, uuid.Nil)
		require.ErrorIs(t, err, ErrHostedZoneMismatch)
	})
	t.Run("inside claimed does not leak project", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
		h.repo.claimExists = true
		err := h.svc.CheckCollision("app.example.com", h.zoneID, uuid.Nil)
		require.ErrorIs(t, err, ErrHostnameClaimed)
		assert.Equal(t, ErrHostnameClaimed.Error(), err.Error(), "message must be the static sentinel (no project name leaked)")
	})
	t.Run("outside foreign record", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{existsForName: true})
		err := h.svc.CheckCollision("app.example.com", h.zoneID, uuid.Nil)
		require.ErrorIs(t, err, ErrForeignRecordExists)
	})
	t.Run("provider error is unavailable", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{existsErr: errors.New("boom")})
		err := h.svc.CheckCollision("app.example.com", h.zoneID, uuid.Nil)
		require.ErrorIs(t, err, ErrDNSProviderUnavailable)
	})
	t.Run("clear", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
		require.NoError(t, h.svc.CheckCollision("app.example.com", h.zoneID, uuid.Nil))
	})
	t.Run("case and trailing dot pass containment", func(t *testing.T) {
		h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
		require.NoError(t, h.svc.CheckCollision("App.Example.com.", h.zoneID, uuid.Nil))
	})
}

func TestEnable_RejectsCollision(t *testing.T) {
	h := newRecHarness(t, "app.example.com", "example.com", "203.0.113.5", "faketest", &recDNSClient{})
	h.repo.claimExists = true
	_, err := h.svc.Enable(h.domainID, h.projectID, h.userID, DNSRecordInput{HostedZoneID: &h.zoneID})
	require.ErrorIs(t, err, ErrHostnameClaimed)
	_, gerr := h.svc.repo.GetByDomainID(h.domainID)
	require.ErrorIs(t, gerr, gorm.ErrRecordNotFound, "no record persisted on collision")
}
