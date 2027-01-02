package services_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/accesslog"
	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const logsTestKey = "test-encryption-key-32-bytes!!!!"

type logsFixture struct {
	svc            *services.LogsService
	project, other uuid.UUID
	domain, route  uuid.UUID
	projectRow     *models.Project
	template       *models.DomainTemplate
	queries        []string
	authorization  string
	block          chan struct{} // when set, the log system answers once it is closed
	waiting        chan struct{}
}

// newLogsFixture has a Loki that returns the given lines whatever it is asked,
// like a log system whose query selected too much.
func newLogsFixture(t *testing.T, lines ...map[string]any) *logsFixture {
	t.Helper()
	f := &logsFixture{project: uuid.New(), other: uuid.New(), domain: uuid.New(), route: uuid.New(), waiting: make(chan struct{}, 10)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.block != nil {
			f.waiting <- struct{}{}
			<-f.block
		} else {
			f.queries = append(f.queries, r.FormValue("query"))
			f.authorization = r.Header.Get("Authorization")
		}
		values := [][]string{}
		for i, l := range lines {
			b, _ := json.Marshal(l)
			values = append(values, []string{fmt.Sprint(time.Now().Add(-time.Duration(i+1) * time.Second).UnixNano()), string(b)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resultType": "streams", "result": []any{map[string]any{"values": values}}}})
	}))
	t.Cleanup(srv.Close)

	token, err := crypto.Encrypt("tok", logsTestKey)
	require.NoError(t, err)
	f.projectRow = &models.Project{ID: f.project, LogsType: "loki", LogsEndpointURL: srv.URL, LogsAuthType: "bearer",
		LogsTokenEncrypted: token, LogsLabelFilters: models.Labels{"cluster": "prod"}}
	f.template = &models.DomainTemplate{ID: uuid.New()}
	route := models.Route{ID: f.route, DomainID: &f.domain, Name: "checkout", K8sRouteName: "checkout-0f0f0f0f", Protocol: models.RouteProtocolHTTP}
	l4 := models.Route{ID: uuid.New(), Protocol: models.RouteProtocolTCP}

	projects, routes, domains := new(mocks.MockProjectRepository), new(mocks.MockRouteRepository), new(mocks.MockDomainRepository)
	templates, attachments := new(mocks.MockDomainTemplateRepository), new(mocks.MockClientAttachmentRepository)
	projects.On("GetByID", f.project).Return(f.projectRow, nil)
	domains.On("GetByID", f.domain).Return(&models.Domain{ID: f.domain, ProjectID: f.project, Namespace: "gw", Hostname: "shop.example.com", DomainTemplateID: &f.template.ID}, nil)
	domains.On("GetByID", mock.Anything).Return(nil, gorm.ErrRecordNotFound)
	routes.On("GetByID", f.route).Return(&route, nil)
	routes.On("GetByID", l4.ID).Return(&l4, nil)
	routes.On("GetByID", mock.Anything).Return(nil, gorm.ErrRecordNotFound)
	routes.On("ListByDomainID", f.domain, 1, 10000, mock.Anything, "", "", "", mock.Anything).Return([]models.Route{route}, int64(1), nil)
	templates.On("GetByID", f.template.ID).Return(f.template, nil)
	attachments.On("ListByRouteID", f.route).Return([]models.ClientRouteAttachment{
		{ClientID: uuid.MustParse("1a2b3c4d-0000-0000-0000-000000000000"), Client: &models.Client{Name: "mobile app"}}}, nil)
	f.svc = services.NewLogsService(projects, routes, domains, templates, attachments, &config.Config{EncryptionKey: logsTestKey})
	return f
}

func logLine(id, route string, extra ...string) map[string]any {
	m := map[string]any{"x-request-id": id, "route_name": route, ":authority": "shop.example.com", "response_code": 200, "x-envoy-origin-path": "/a?t=s3cret"}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return m
}

func entryIDs(r *services.LogsResult) []string {
	out := []string{}
	for _, e := range r.Entries {
		out = append(out, e.Details["x-request-id"])
	}
	return out
}

func TestLogs_OnlyTheProjectsOwnRequestsAreReturned(t *testing.T) {
	f := newLogsFixture(t,
		logLine("own", "httproute/gw/checkout-0f0f0f0f/rule/0"),
		logLine("client", "httproute/gw/checkout-0f0f0f0f-ak-1a2b3c4d/rule/0"),
		logLine("gone-client", "httproute/gw/checkout-0f0f0f0f-ak-99999999/rule/0"),
		logLine("foreign", "httproute/gw/other-00000000/rule/0"),
		logLine("unmatched", "-", "response_flags", "NR"),
		logLine("foreign-host", "-", "response_flags", "NR", ":authority", "admin.example.com"),
		logLine("route-not-logged", "-"),
	)
	ctx, req := context.Background(), services.LogsRequest{Range: "15m"}

	res, err := f.svc.RouteLogs(ctx, f.project, f.route, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"own", "client", "gone-client"}, entryIDs(res))
	assert.Equal(t, []string{"", "mobile app", "Removed client 99999999"},
		[]string{res.Entries[0].ClientName, res.Entries[1].ClientName, res.Entries[2].ClientName})
	assert.True(t, res.ValuesHidden)
	b, _ := json.Marshal(res)
	assert.NotContains(t, string(b), "s3cret")
	assert.Equal(t, "Bearer tok", f.authorization)
	assert.Contains(t, f.queries[0], `{cluster="prod"}`)

	res, err = f.svc.DomainLogs(ctx, f.project, f.domain, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"own", "client", "gone-client", "unmatched"}, entryIDs(res))
}

func TestLogs_AnotherProjectsRouteOrDomainIsNotFound(t *testing.T) {
	f := newLogsFixture(t, logLine("own", "httproute/gw/checkout-0f0f0f0f/rule/0"))
	ctx, req := context.Background(), services.LogsRequest{Range: "15m"}
	_, err := f.svc.RouteLogs(ctx, f.other, f.route, req)
	assert.ErrorIs(t, err, services.ErrRouteNotFound)
	_, err = f.svc.DomainLogs(ctx, f.other, f.domain, req)
	assert.ErrorIs(t, err, services.ErrDomainNotFound)
	_, err = f.svc.RouteLogs(ctx, f.project, uuid.New(), req)
	assert.ErrorIs(t, err, services.ErrRouteNotFound)
	_, err = f.svc.DomainLogs(ctx, f.project, uuid.New(), req)
	assert.ErrorIs(t, err, services.ErrDomainNotFound)
	assert.Empty(t, f.queries, "the log system is not asked")
}

// The cursor carries fingerprints of whole entries, hidden values included.
func TestLogs_CursorIsSealedAndKeepsTheSearchedTime(t *testing.T) {
	lines := []map[string]any{}
	for i := 0; i < 101; i++ {
		lines = append(lines, logLine(fmt.Sprint(i), "httproute/gw/checkout-0f0f0f0f/rule/0"))
	}
	f := newLogsFixture(t, lines...)
	ctx := context.Background()
	first, err := f.svc.RouteLogs(ctx, f.project, f.route, services.LogsRequest{Range: "15m"})
	require.NoError(t, err)
	require.NotEmpty(t, first.NextCursor)
	assert.Equal(t, 15*time.Minute, first.End.Sub(first.Start))
	_, err = accesslog.OpenCursor(first.NextCursor, logsTestKey)
	require.NoError(t, err)
	_, err = accesslog.OpenCursor(first.NextCursor, "another-encryption-key-32-bytes!")
	require.Error(t, err)

	older, err := f.svc.RouteLogs(ctx, f.project, f.route, services.LogsRequest{Range: "nonsense", Cursor: first.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, first.Start.UnixNano(), older.Start.UnixNano())
	assert.True(t, older.End.Before(first.End))
}

func TestLogs_RequestIsChecked(t *testing.T) {
	f := newLogsFixture(t)
	now := time.Now()
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	for name, req := range map[string]services.LogsRequest{
		"range":          {Range: "30d"},
		"only start":     {Start: at(-time.Hour)},
		"end first":      {Start: at(0), End: at(-time.Hour)},
		"over 7 days":    {Start: at(-8 * 24 * time.Hour), End: at(0)},
		"cursor":         {Cursor: "nonsense"},
		"filter":         {Range: "15m", Filters: accesslog.Filters{Status: "9xx"}},
		"guess a secret": {Range: "15m", Filters: accesslog.Filters{Path: "/a?t=s"}},
	} {
		_, err := f.svc.RouteLogs(context.Background(), f.project, f.route, req)
		assert.ErrorIs(t, err, services.ErrInvalidLogsRequest, name)
	}
	assert.Empty(t, f.queries)
	_, err := f.svc.RouteLogs(context.Background(), f.project, f.route, services.LogsRequest{Start: at(-50 * time.Hour), End: at(-49 * time.Hour)})
	assert.NoError(t, err)
}

func TestLogs_NotConfigured(t *testing.T) {
	f := newLogsFixture(t)
	f.projectRow.LogsEndpointURL = ""
	res, err := f.svc.RouteLogs(context.Background(), f.project, f.route, services.LogsRequest{Range: "15m"})
	require.NoError(t, err)
	assert.False(t, res.Configured)
	assert.NotNil(t, res.Entries)
}

func TestLogs_AtMostFourQueriesAtOncePerProject(t *testing.T) {
	f := newLogsFixture(t)
	f.block = make(chan struct{})
	ask := func() error {
		_, err := f.svc.RouteLogs(context.Background(), f.project, f.route, services.LogsRequest{Range: "15m"})
		return err
	}
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { errs <- ask() }()
	}
	for i := 0; i < 4; i++ {
		<-f.waiting
	}
	assert.ErrorIs(t, ask(), services.ErrTooManyLogQueries)
	close(f.block)
	for i := 0; i < 4; i++ {
		assert.NoError(t, <-errs)
	}
	assert.NoError(t, ask(), "free again")
}

func TestLogs_SetupIssue(t *testing.T) {
	preset := map[string]string{"route_name": "%ROUTE_NAME%", ":authority": "%REQ(:AUTHORITY)%", "response_code": "%RESPONSE_CODE%"}
	file := models.TelemetryAccessLogSink{Type: "file"}
	for name, tc := range map[string]struct {
		cfg  *models.TelemetryAccessLogConfig
		want string
	}{
		"Envoy Gateway's default": {nil, ""},
		"preset":                  {&models.TelemetryAccessLogConfig{Format: models.TelemetryAccessLogFormat{Type: "json", JSON: preset}, Sink: file}, ""},
		"off":                     {&models.TelemetryAccessLogConfig{Format: models.TelemetryAccessLogFormat{Type: "disabled"}}, "disabled"},
		"text":                    {&models.TelemetryAccessLogConfig{Format: models.TelemetryAccessLogFormat{Type: "text", Text: "x"}, Sink: file}, "text_format"},
		"OpenTelemetry":           {&models.TelemetryAccessLogConfig{Format: models.TelemetryAccessLogFormat{Type: "json", JSON: preset}, Sink: models.TelemetryAccessLogSink{Type: "otel"}}, "opentelemetry_sink"},
		"old preset":              {&models.TelemetryAccessLogConfig{Format: models.TelemetryAccessLogFormat{Type: "json", JSON: map[string]string{"path": "%REQ(:PATH)%"}}, Sink: file}, "missing_fields"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLogsFixture(t)
			f.template.TelemetryAccessLog = tc.cfg
			res, err := f.svc.DomainLogs(context.Background(), f.project, f.domain, services.LogsRequest{Range: "15m"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.SetupIssue)
		})
	}
}

func TestLogs_TestConnection(t *testing.T) {
	test := func(f *logsFixture) *services.LogsTestResult {
		res, err := f.svc.TestConnection(context.Background(), f.project)
		require.NoError(t, err)
		return res
	}
	assert.Equal(t, &services.LogsTestResult{OK: true}, test(newLogsFixture(t, logLine("a", "httproute/gw/x/rule/0"))))
	assert.Contains(t, test(newLogsFixture(t)).Warning, "No Envoy access logs")
	assert.Contains(t, test(newLogsFixture(t, logLine("a", "-"))).Warning, "none of them names a route")
	unreadable := test(newLogsFixture(t, map[string]any{"status": 200, "upstream_cluster": "httproute/gw/x/rule/0"})).Warning
	assert.Equal(t, "Envoy access logs were found, but without the fields route and domain pages need: :authority, response_code, route_name. "+
		"In the gateway template's access log settings, choose “JSON (recommended)”, then redeploy its gateways. "+
		"If it already uses that format, check that your collector keeps the JSON as it is.", unreadable)
	assert.Contains(t, test(newLogsFixture(t, map[string]any{"log": "httproute/"})).Warning, "without the fields")
	f := newLogsFixture(t)
	f.projectRow.LogsEndpointURL = "http://127.0.0.1:1"
	assert.Contains(t, test(f).Error, "can't be reached")
}

func TestProjectService_Update_LogsSettings(t *testing.T) {
	loki := func(change func(*services.LogsSettingsInput)) services.LogsSettingsInput {
		in := services.LogsSettingsInput{LogsType: strp("loki"), LogsEndpointURL: strp("https://loki.example"), LogsLabelFilters: &models.Labels{"cluster": "prod"}}
		if change != nil {
			change(&in)
		}
		return in
	}
	update := func(t *testing.T, before func(*models.Project), in services.LogsSettingsInput) (*models.Project, error) {
		svc, repo := newTestProjectService()
		p := apiTokenProject(uuid.New())
		p.LogsAuthType = "none"
		if before != nil {
			before(p)
		}
		repo.On("GetByID", p.ID).Return(p, nil)
		repo.On("Update", mock.Anything).Return(nil)
		got, err := svc.Update(p.ID, &services.UpdateProjectInput{LogsSettingsInput: in})
		if err != nil {
			repo.AssertNotCalled(t, "Update", mock.Anything)
		}
		return got, err
	}

	got, err := update(t, nil, loki(func(in *services.LogsSettingsInput) { in.LogsAuthType, in.LogsToken = strp("bearer"), strp("tok") }))
	require.NoError(t, err)
	plain, err := crypto.Decrypt(got.LogsTokenEncrypted, logsTestKey)
	require.NoError(t, err)
	assert.Equal(t, "tok", plain)
	b, _ := json.Marshal(got)
	assert.NotContains(t, string(b), got.LogsTokenEncrypted)

	for name, in := range map[string]services.LogsSettingsInput{
		"no type":                {LogsEndpointURL: strp("https://loki.example")},
		"unknown type":           loki(func(in *services.LogsSettingsInput) { in.LogsType = strp("splunk") }),
		"Loki without a label":   loki(func(in *services.LogsSettingsInput) { in.LogsLabelFilters = &models.Labels{} }),
		"Loki label with a dash": loki(func(in *services.LogsSettingsInput) { in.LogsLabelFilters = &models.Labels{"k8s-cluster": "x"} }),
		"injection":              loki(func(in *services.LogsSettingsInput) { in.LogsLabelFilters = &models.Labels{`a="b"} or {c`: "x"} }),
		"empty value":            loki(func(in *services.LogsSettingsInput) { in.LogsLabelFilters = &models.Labels{"cluster": ""} }),
		"header injection":       loki(func(in *services.LogsSettingsInput) { in.LogsTenant = strp("a\r\nX: y") }),
		"bad certificate":        loki(func(in *services.LogsSettingsInput) { in.LogsCACert = strp("nope") }),
		"auth type":              loki(func(in *services.LogsSettingsInput) { in.LogsAuthType = strp("digest") }),
	} {
		_, err := update(t, nil, in)
		assert.ErrorIs(t, err, services.ErrInvalidLogsSettings, name)
	}

	// VictoriaLogs needs no label, and its field names are freer.
	_, err = update(t, nil, services.LogsSettingsInput{LogsType: strp("victorialogs"), LogsEndpointURL: strp("https://vl.example"), LogsTenant: strp("12:3")})
	assert.NoError(t, err)
	_, err = update(t, nil, services.LogsSettingsInput{LogsType: strp("victorialogs"), LogsEndpointURL: strp("https://vl.example"), LogsLabelFilters: &models.Labels{"kubernetes.pod_labels.k8s-app": "x"}})
	assert.NoError(t, err)

	// A stored credential never goes to a new address.
	stored := func(p *models.Project) {
		p.LogsType, p.LogsEndpointURL, p.LogsAuthType, p.LogsTokenEncrypted = "loki", "https://old.example", "bearer", "enc"
		p.LogsLabelFilters = models.Labels{"cluster": "prod"}
	}
	_, err = update(t, stored, services.LogsSettingsInput{LogsEndpointURL: strp("https://new.example")})
	assert.ErrorIs(t, err, services.ErrCredentialRebindRequired)
	got, err = update(t, stored, services.LogsSettingsInput{LogsEndpointURL: strp("")})
	require.NoError(t, err)
	assert.Empty(t, got.LogsTokenEncrypted)
	got, err = update(t, stored, services.LogsSettingsInput{})
	require.NoError(t, err)
	assert.Equal(t, "enc", got.LogsTokenEncrypted)
}
