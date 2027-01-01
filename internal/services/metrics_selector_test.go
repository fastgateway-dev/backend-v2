package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Cluster names as Envoy Gateway builds them (internal/gatewayapi/helpers.go,
// irRoutePrefix + irRouteDestinationName): the lowercased kind, then the
// namespace and name of the Kubernetes object, not of the FastGateway route.
const (
	checkoutCluster  = "httproute/gw/checkout-0f0f0f0f/rule/0"
	checkoutRule2    = "httproute/gw/checkout-0f0f0f0f/rule/2/backend/1"
	checkoutClient   = "httproute/gw/checkout-0f0f0f0f-ak-1a2b3c4d/rule/0"
	greeterCluster   = "grpcroute/gw/greeter-deadbeef/rule/0"
	otherDomain      = "httproute/gw/admin-cafecafe/rule/0"
	otherNamespace   = "httproute/gw2/checkout-0f0f0f0f/rule/0"
	longerName       = "httproute/gw/checkout-0f0f0f0f-v2-11111111/rule/0"
	nameAsSuffix     = "httproute/gw/my-checkout-0f0f0f0f/rule/0"
	wrongKindCluster = "grpcroute/gw/checkout-0f0f0f0f/rule/0"
)

func selectorRoutes() []models.Route {
	return []models.Route{
		{ID: uuid.New(), Name: "checkout", K8sRouteName: "checkout-0f0f0f0f", Protocol: models.RouteProtocolHTTP},
		{ID: uuid.New(), Name: "greeter", K8sRouteName: "greeter-deadbeef", Protocol: models.RouteProtocolGRPC},
	}
}

// matchesSelector evaluates the selector's pattern as Prometheus does:
// unquote the string, then anchor the regular expression at both ends.
func matchesSelector(t *testing.T, selector, cluster string) bool {
	t.Helper()
	m := regexp.MustCompile(`^envoy_cluster_name=~("(?:[^"\\]|\\.)*")`).FindStringSubmatch(selector)
	require.NotNil(t, m, "selector %s", selector)
	pattern, err := strconv.Unquote(m[1])
	require.NoError(t, err)
	return regexp.MustCompile("^(?s:" + pattern + ")$").MatchString(cluster)
}

func TestRoutesClusterSelector_SelectsOnlyTheGivenRoutes(t *testing.T) {
	sel := routesClusterSelector("gw", selectorRoutes(), nil)
	for _, c := range []string{checkoutCluster, checkoutRule2, checkoutClient, greeterCluster} {
		assert.True(t, matchesSelector(t, sel, c), c)
	}
	for _, c := range []string{otherDomain, otherNamespace, longerName, nameAsSuffix, wrongKindCluster} {
		assert.False(t, matchesSelector(t, sel, c), c)
	}
}

// Rows from before the Kubernetes name was stored fall back to the route name
// and never to an empty segment, which would select the whole namespace.
func TestRoutesClusterSelector_LegacyRow(t *testing.T) {
	sel := routesClusterSelector("gw", []models.Route{{Name: "legacy.v1", Protocol: models.RouteProtocolHTTP}}, nil)
	assert.True(t, matchesSelector(t, sel, "httproute/gw/legacy.v1/rule/0"))
	assert.False(t, matchesSelector(t, sel, "httproute/gw/legacyXv1/rule/0"), "a dot is not a wildcard")
	assert.False(t, matchesSelector(t, sel, checkoutCluster))
}

func TestMetricsFilterMatchers_SortedAndEscaped(t *testing.T) {
	assert.Equal(t, "", metricsFilterMatchers(nil))
	assert.Equal(t, `,cluster="prod",region="ap \"1\"\\"`,
		metricsFilterMatchers(models.Labels{"region": `ap "1"\`, "cluster": "prod"}))
}

func TestValidateMetricsLabelFilters(t *testing.T) {
	require.NoError(t, validateMetricsLabelFilters(nil))
	require.NoError(t, validateMetricsLabelFilters(models.Labels{}))
	require.NoError(t, validateMetricsLabelFilters(models.Labels{"cluster": "prod/eu 1", "_k8s_cluster": "é"}))

	tooMany := models.Labels{}
	for i := 0; i <= models.MaxLabels; i++ {
		tooMany["l"+strconv.Itoa(i)] = "v"
	}
	for name, filters := range map[string]models.Labels{
		"too many":        tooMany,
		"empty name":      {"": "v"},
		"dash in name":    {"my-cluster": "v"},
		"query in name":   {`a="b"} or vector(1) #`: "v"},
		"internal label":  {"__name__": "up"},
		"bucket label":    {"le": "1"},
		"our own label":   {"envoy_cluster_name": "x"},
		"empty value":     {"cluster": ""},
		"long value":      {"cluster": strings.Repeat("a", 257)},
		"line break":      {"cluster": "a\nb"},
		"not valid UTF-8": {"cluster": "a\xff"},
	} {
		assert.ErrorIs(t, validateMetricsLabelFilters(filters), ErrInvalidMetricsLabelFilter, name)
	}
}

func clusterSamples(values map[string]float64) *PromInstantResult {
	res := &PromInstantResult{}
	for c, v := range values {
		res.Samples = append(res.Samples, PromSample{Labels: map[string]string{"envoy_cluster_name": c}, Value: v})
	}
	return res
}

func TestTopRoutes_AddsUpRulesAndClients(t *testing.T) {
	routes := selectorRoutes()
	all := clusterSamples(map[string]float64{checkoutCluster: 2, checkoutRule2: 3, checkoutClient: 5, greeterCluster: 20, otherDomain: 99})
	errs := clusterSamples(map[string]float64{checkoutClient: 1, greeterCluster: 0})

	assert.Equal(t, []TopRouteEntry{
		{RouteID: routes[1].ID, RouteName: "greeter", Value: 20},
		{RouteID: routes[0].ID, RouteName: "checkout", Value: 10},
	}, topRoutes(all, nil, "gw", routes))
	assert.Equal(t, []TopRouteEntry{
		{RouteID: routes[0].ID, RouteName: "checkout", Value: 10},
		{RouteID: routes[1].ID, RouteName: "greeter", Value: 0},
	}, topRoutes(errs, all, "gw", routes))
}

// A route may itself be called "...-ak"; its Kubernetes name then looks like a
// client's of another route.
func TestTopRoutes_RouteNamedLikeAClient(t *testing.T) {
	routes := []models.Route{
		{ID: uuid.New(), Name: "pay", K8sRouteName: "pay"},
		{ID: uuid.New(), Name: "pay-ak", K8sRouteName: "pay-ak-12345678"},
	}
	got := topRoutes(clusterSamples(map[string]float64{"httproute/gw/pay-ak-12345678/rule/0": 4}), nil, "gw", routes)
	require.Len(t, got, 1)
	assert.Equal(t, routes[1].ID, got[0].RouteID)
}

func TestTopRoutes_LimitAndNoTraffic(t *testing.T) {
	var routes []models.Route
	values := map[string]float64{}
	for i := 0; i < 7; i++ {
		name := "r" + strconv.Itoa(i)
		routes = append(routes, models.Route{ID: uuid.New(), Name: name, K8sRouteName: name})
		values["httproute/gw/"+name+"/rule/0"] = float64(i)
	}
	got := topRoutes(clusterSamples(values), nil, "gw", routes)
	require.Len(t, got, 5)
	assert.Equal(t, "r6", got[0].RouteName)
	assert.Empty(t, topRoutes(clusterSamples(values), clusterSamples(nil), "gw", routes), "no total, no percentage")
	assert.NotNil(t, topRoutes(nil, nil, "gw", routes))
}

// filteredProject sets up a project with a label filter that owns domainID.
func filteredProject(pRepo *metricsTestProjectRepo, dRepo *metricsTestDomainRepo, filters models.Labels) (projectID, domainID uuid.UUID) {
	projectID, domainID = uuid.New(), uuid.New()
	pRepo.On("GetByID", projectID).Return(&models.Project{ID: projectID, MetricsEndpointURL: "http://prom:9090", MetricsAuthType: "none", MetricsLabelFilters: filters}, nil)
	dRepo.On("GetByID", domainID).Return(&models.Domain{ID: domainID, ProjectID: projectID, Namespace: "gw"}, nil)
	return projectID, domainID
}

func TestMetrics_EveryQueryCarriesTheLabelFilter(t *testing.T) {
	filters := models.Labels{"cluster": "prod"}
	routes := selectorRoutes()

	requireFiltered := func(t *testing.T, fake *fakePromClient, want int) {
		t.Helper()
		queries := append(append([]string{}, fake.instantQueries...), fake.rangeQueries...)
		require.Len(t, queries, want)
		for _, q := range queries {
			// Every selector, as a query can hold more than one.
			assert.Equal(t, strings.Count(q, "{envoy_"), strings.Count(q, `,cluster="prod"`), q)
		}
	}

	t.Run("route", func(t *testing.T) {
		fake := &fakePromClient{}
		svc, pRepo, rRepo, dRepo := newMetricsServiceWithRoute(fake)
		projectID, domainID := filteredProject(pRepo, dRepo, filters)
		route := routes[0]
		route.DomainID = &domainID
		rRepo.On("GetByID", route.ID).Return(&route, nil)
		_, err := svc.GetRouteMetrics(context.Background(), projectID, route.ID, "1h")
		require.NoError(t, err)
		requireFiltered(t, fake, 7)
	})
	t.Run("domain", func(t *testing.T) {
		fake := &fakePromClient{}
		svc, pRepo, rRepo, dRepo := newMetricsServiceWithRoute(fake)
		projectID, domainID := filteredProject(pRepo, dRepo, filters)
		expectDomainRoutes(rRepo, domainID, routes)
		_, err := svc.GetDomainMetrics(context.Background(), projectID, domainID, "1h")
		require.NoError(t, err)
		requireFiltered(t, fake, 9)
		for _, q := range fake.rangeQueries {
			sel := q[strings.Index(q, "envoy_cluster_name"):]
			assert.True(t, matchesSelector(t, sel, checkoutClient))
			assert.False(t, matchesSelector(t, sel, otherDomain), "another domain of the namespace")
		}
	})
	t.Run("stream", func(t *testing.T) {
		fake := &fakePromClient{}
		svc, pRepo, rRepo, sRepo := newL4MetricsService(fake)
		projectID, streamID := uuid.New(), uuid.New()
		pRepo.On("GetByID", projectID).Return(&models.Project{ID: projectID, MetricsEndpointURL: "http://prom:9090", MetricsLabelFilters: filters}, nil)
		sRepo.On("GetByID", streamID).Return(&models.Stream{ID: streamID, ProjectID: projectID, Namespace: "gw"}, nil)
		rRepo.On("ListActiveByStreamID", streamID).Return([]models.Route{
			{Name: "pg", K8sRouteName: "pg-1a2b3c4d", Protocol: models.RouteProtocolTCP},
			{Name: "dns", K8sRouteName: "dns-1a2b3c4d", Protocol: models.RouteProtocolUDP},
		}, nil)
		_, err := svc.StreamL4Metrics(context.Background(), projectID.String(), streamID.String())
		require.NoError(t, err)
		requireFiltered(t, fake, 8)
	})
}

func TestMetrics_DomainWithoutRoutesSendsNoQuery(t *testing.T) {
	fake := &fakePromClient{}
	svc, pRepo, rRepo, dRepo := newMetricsServiceWithRoute(fake)
	projectID, domainID := filteredProject(pRepo, dRepo, nil)
	expectDomainRoutes(rRepo, domainID, nil)
	res, err := svc.GetDomainMetrics(context.Background(), projectID, domainID, "1h")
	require.NoError(t, err)
	assert.Empty(t, fake.rangeQueries)
	assert.Empty(t, fake.instantQueries)
	assert.Zero(t, res.TotalRequests)
	assert.NotNil(t, res.Rps.Class2xx)
	assert.NotNil(t, res.TopRoutesByRps)
	assert.NotNil(t, res.TopRoutesByErrorRate)
}

func TestMetrics_OtherProjectsRouteAndDomainAreNotFound(t *testing.T) {
	fake := &fakePromClient{}
	svc, pRepo, rRepo, dRepo := newMetricsServiceWithRoute(fake)
	_, domainID := filteredProject(pRepo, dRepo, nil)
	mine := uuid.New()
	pRepo.On("GetByID", mine).Return(&models.Project{ID: mine, MetricsEndpointURL: "http://prom:9090"}, nil)
	route := models.Route{ID: uuid.New(), Name: "x", DomainID: &domainID}
	rRepo.On("GetByID", route.ID).Return(&route, nil)

	_, err := svc.GetDomainMetrics(context.Background(), mine, domainID, "1h")
	assert.ErrorIs(t, err, ErrDomainNotFound)
	_, err = svc.GetRouteMetrics(context.Background(), mine, route.ID, "1h")
	assert.ErrorIs(t, err, ErrRouteNotFound)
	assert.Empty(t, fake.rangeQueries)
}

func TestTestConnection_WarnsWhenTheFilterMatchesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		filters models.Labels
		found   *PromInstantResult
		warning bool
		queries int
	}{
		"no filter":       {nil, &PromInstantResult{}, false, 1},
		"filter matches":  {models.Labels{"cluster": "prod"}, vec(3), false, 2},
		"filter is wrong": {models.Labels{"cluster": "prdo"}, &PromInstantResult{}, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakePromClient{instantRes: tc.found}
			svc, repo := newMetricsServiceForTest(fake)
			id := uuid.New()
			repo.On("GetByID", id).Return(&models.Project{ID: id, MetricsEndpointURL: "http://prom:9090", MetricsLabelFilters: tc.filters}, nil)
			res, err := svc.TestConnection(context.Background(), id)
			require.NoError(t, err)
			assert.True(t, res.OK)
			assert.Equal(t, tc.warning, res.Warning != "")
			assert.Len(t, fake.instantQueries, tc.queries)
		})
	}
}

func TestPromClient_LongQueryIsSentAsAForm(t *testing.T) {
	var method, query, auth, rawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, query, auth, rawQuery = r.Method, r.FormValue("query"), r.Header.Get("Authorization"), r.URL.RawQuery
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	c := NewPromClient(PromClientConfig{EndpointURL: srv.URL, AuthType: "bearer", Token: "t", Timeout: time.Second})

	_, err := c.QueryInstant(context.Background(), "up")
	require.NoError(t, err)
	assert.Equal(t, http.MethodGet, method)

	long := "up{a=~\"" + strings.Repeat("x|", 4000) + "\"}"
	_, err = c.QueryInstant(context.Background(), long)
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, method)
	assert.Equal(t, long, query)
	assert.Equal(t, "Bearer t", auth)
	assert.Empty(t, rawQuery)
}

// Prometheus answers a bare number with a scalar. The server here does the
// same, so a connection test that asks for one fails as it would for real.
func TestTestConnection_WorksWithPrometheusScalars(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("query") == "1" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[1798806385.96,"1"]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1798806385.96,"1"]}]}}`))
	}))
	defer srv.Close()
	svc, repo := newMetricsServiceForTest(nil)
	svc.clientFactory = defaultPromClientFactory
	id := uuid.New()
	repo.On("GetByID", id).Return(&models.Project{ID: id, MetricsEndpointURL: srv.URL}, nil)
	res, err := svc.TestConnection(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, res.OK, res.Error)
}
