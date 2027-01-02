package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/accesslog"
	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/crypto"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	// ErrInvalidLogsRequest is returned for filters or times that can't be used.
	ErrInvalidLogsRequest = errors.New("invalid logs request")
	// ErrLogsNotAvailableForL4 is returned for TCP and UDP routes.
	ErrLogsNotAvailableForL4 = errors.New("access logs are not available for TCP and UDP routes")
	// ErrTooManyLogQueries is returned when a project has too many at once.
	ErrTooManyLogQueries = errors.New("too many log queries are running for this project, try again in a moment")
)

const maxLogQueriesPerProject = 4

// logsPageTimeout bounds one page, however many queries it takes.
const logsPageTimeout = 10 * time.Second

// Why a domain's gateway doesn't write logs that can be shown.
const (
	LogsIssueDisabled      = "disabled"
	LogsIssueText          = "text_format"
	LogsIssueOpenTelemetry = "opentelemetry_sink"
	LogsIssueMissingFields = "missing_fields"
)

// LogsRequest is what a person asks for.
type LogsRequest struct {
	Range      string // 15m, 1h, 6h, 24h or 7d; ignored with Start and End
	Start, End *time.Time
	Filters    accesslog.Filters
	Cursor     string
	// Reveal shows query string values and unknown fields. The caller checks
	// that the person may see them, and records it.
	Reveal bool
}

// LogsResult is a page of access logs.
type LogsResult struct {
	Configured   bool              `json:"configured"`
	Entries      []accesslog.Entry `json:"entries"`
	NextCursor   string            `json:"nextCursor,omitempty"`
	ValuesHidden bool              `json:"valuesHidden"`
	// EntriesSkipped is set when too many entries shared one timestamp.
	EntriesSkipped bool `json:"entriesSkipped,omitempty"`
	// Start and End are the time that was searched, for the audit log.
	Start time.Time `json:"-"`
	End   time.Time `json:"-"`
	// SetupIssue names the gateway template setting that keeps logs away.
	SetupIssue string `json:"setupIssue,omitempty"`
}

// LogsTestResult is the outcome of testing the settings.
type LogsTestResult struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
}

// LogsClient is the part of accesslog.Client the service uses.
type LogsClient interface {
	accesslog.Fetcher
	Probe(ctx context.Context, start, end time.Time) ([]accesslog.Record, error)
	Close()
}

// LogsTemplateReader and LogsAttachmentReader are the lookups it needs.
type LogsTemplateReader interface {
	GetByID(id uuid.UUID) (*models.DomainTemplate, error)
}

// LogsAttachmentReader lists the clients of a route.
type LogsAttachmentReader interface {
	ListByRouteID(routeID uuid.UUID) ([]models.ClientRouteAttachment, error)
}

// LogsService shows a project's access logs on its route and domain pages.
type LogsService struct {
	projects    repository.ProjectRepositoryInterface
	routes      repository.RouteRepositoryInterface
	domains     repository.DomainRepositoryInterface
	templates   LogsTemplateReader
	attachments LogsAttachmentReader
	config      *config.Config
	newClient   func(accesslog.Config) (LogsClient, error)

	mu      sync.Mutex
	running map[uuid.UUID]int
}

// NewLogsService returns a LogsService.
func NewLogsService(
	projects repository.ProjectRepositoryInterface,
	routes repository.RouteRepositoryInterface,
	domains repository.DomainRepositoryInterface,
	templates LogsTemplateReader,
	attachments LogsAttachmentReader,
	cfg *config.Config,
) *LogsService {
	return &LogsService{
		projects: projects, routes: routes, domains: domains, templates: templates, attachments: attachments, config: cfg,
		newClient: func(c accesslog.Config) (LogsClient, error) { return accesslog.NewClient(c) },
		running:   map[uuid.UUID]int{},
	}
}

// RouteLogs returns requests of one HTTP or gRPC route and its clients.
func (s *LogsService) RouteLogs(ctx context.Context, projectID, routeID uuid.UUID, req LogsRequest) (*LogsResult, error) {
	route, err := s.routes.GetByID(routeID)
	if err != nil {
		return nil, notFoundAs(err, ErrRouteNotFound)
	}
	if route.IsL4() {
		return nil, ErrLogsNotAvailableForL4
	}
	if route.DomainID == nil {
		return nil, ErrRouteNotFound
	}
	domain, err := s.domains.GetByID(*route.DomainID)
	if err != nil {
		return nil, notFoundAs(err, ErrRouteNotFound)
	}
	if domain.ProjectID != projectID {
		return nil, ErrRouteNotFound
	}
	return s.logs(ctx, domain, accesslog.Scope{Routes: logRoutes(domain, []models.Route{*route})}, req)
}

// DomainLogs returns requests for a domain's hostname, including those that
// matched no route.
func (s *LogsService) DomainLogs(ctx context.Context, projectID, domainID uuid.UUID, req LogsRequest) (*LogsResult, error) {
	domain, err := s.domains.GetByID(domainID)
	if err != nil {
		return nil, notFoundAs(err, ErrDomainNotFound)
	}
	if domain.ProjectID != projectID || domain.Hostname == "" {
		return nil, ErrDomainNotFound
	}
	routes, _, err := s.routes.ListByDomainID(domainID, 1, 10000, nil, "", "", "", nil)
	if err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}
	return s.logs(ctx, domain, accesslog.Scope{Routes: logRoutes(domain, routes), Hostname: domain.Hostname}, req)
}

func logRoutes(domain *models.Domain, routes []models.Route) []accesslog.Route {
	out := make([]accesslog.Route, len(routes))
	for i, r := range routes {
		kind := "httproute"
		if r.Protocol == models.RouteProtocolGRPC {
			kind = "grpcroute"
		}
		out[i] = accesslog.Route{ID: r.ID, Name: r.Name, Kind: kind, Namespace: domain.Namespace, Object: routeObjectName(r)}
	}
	return out
}

func (s *LogsService) logs(ctx context.Context, domain *models.Domain, scope accesslog.Scope, req LogsRequest) (*LogsResult, error) {
	q := accesslog.Query{Scope: scope, Filters: req.Filters, Reveal: req.Reveal}
	if err := req.Filters.Validate(req.Reveal); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidLogsRequest, err)
	}
	var cursor *accesslog.Cursor
	var err error
	if req.Cursor != "" {
		if cursor, err = accesslog.OpenCursor(req.Cursor, s.config.EncryptionKey); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidLogsRequest, err)
		}
		q.Start, q.End = time.Unix(0, cursor.Start), time.Unix(0, cursor.Last)
	} else if q.Start, q.End, err = logsTimes(req, time.Now()); err != nil {
		return nil, err
	}

	project, err := s.projects.GetByID(domain.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	res := &LogsResult{Entries: []accesslog.Entry{}, ValuesHidden: !req.Reveal, Start: q.Start, End: q.End}
	if project.LogsEndpointURL == "" {
		return res, nil
	}
	res.Configured = true
	if domain.DomainTemplateID != nil {
		// Only an explanation; without the template the logs still show.
		if t, err := s.templates.GetByID(*domain.DomainTemplateID); err == nil {
			res.SetupIssue = logsSetupIssue(t.TelemetryAccessLog)
		}
	}

	client, done, err := s.start(project)
	if err != nil {
		return nil, err
	}
	defer done()
	// One page can take several queries; together they get the time of one.
	ctx, cancel := context.WithTimeout(ctx, logsPageTimeout)
	defer cancel()
	page, err := accesslog.Read(ctx, client, q, cursor)
	if err != nil {
		return nil, err
	}
	s.nameClients(page.Entries)
	res.Entries, res.EntriesSkipped = page.Entries, page.Skipped
	if page.Next != nil {
		if res.NextCursor, err = page.Next.Seal(s.config.EncryptionKey); err != nil {
			return nil, fmt.Errorf("seal logs cursor: %w", err)
		}
	}
	return res, nil
}

// start opens the project's log system, unless too many queries are running.
func (s *LogsService) start(p *models.Project) (LogsClient, func(), error) {
	cfg := accesslog.Config{
		Type: p.LogsType, URL: p.LogsEndpointURL, AuthType: p.LogsAuthType, Username: p.LogsUsername,
		TLSSkipVerify: p.LogsTLSSkipVerify, CACert: p.LogsCACert, Tenant: p.LogsTenant, Labels: p.LogsLabelFilters,
	}
	for _, secret := range []struct {
		encrypted string
		out       *string
	}{{p.LogsTokenEncrypted, &cfg.Token}, {p.LogsPasswordEncrypted, &cfg.Password}} {
		if secret.encrypted == "" {
			continue
		}
		plain, err := crypto.Decrypt(secret.encrypted, s.config.EncryptionKey)
		if err != nil {
			return nil, nil, fmt.Errorf("decrypt logs credential: %w", err)
		}
		*secret.out = plain
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[p.ID] >= maxLogQueriesPerProject {
		return nil, nil, ErrTooManyLogQueries
	}
	client, err := s.newClient(cfg)
	if err != nil {
		return nil, nil, err
	}
	s.running[p.ID]++
	return client, func() {
		client.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.running[p.ID]--; s.running[p.ID] == 0 {
			delete(s.running, p.ID)
		}
	}, nil
}

// TestConnection reports whether the settings lead to readable access logs.
func (s *LogsService) TestConnection(ctx context.Context, projectID uuid.UUID) (*LogsTestResult, error) {
	project, err := s.projects.GetByID(projectID)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	if project.LogsEndpointURL == "" {
		return &LogsTestResult{Error: "no log system is set for this project"}, nil
	}
	client, done, err := s.start(project)
	if err != nil {
		return &LogsTestResult{Error: err.Error()}, nil
	}
	defer done()
	now := time.Now()
	records, err := client.Probe(ctx, now.Add(-time.Hour), now)
	if err != nil {
		return &LogsTestResult{Error: err.Error()}, nil
	}
	res := &LogsTestResult{OK: true}
	if len(records) == 0 {
		res.Warning = "No Envoy access logs in the last hour match the log filter."
		return res, nil
	}
	readable := false
	for _, r := range records {
		if r.Readable() && r.NamesRoute() {
			return res, nil
		}
		readable = readable || r.Readable()
	}
	if readable {
		res.Warning = "Envoy access logs were found, but none of them names a route, so route pages would stay empty. Unless there was only traffic without a route, add route_name to the JSON format in the gateway template."
		return res, nil
	}
	res.Warning = "Envoy access logs were found, but not in a format that can be read. Use the JSON format in the gateway template, and a collector that keeps the JSON as it is."
	if missing := accesslog.MissingFields(records); len(missing) > 0 {
		res.Warning = "Envoy access logs were found, but without the fields route and domain pages need: " + strings.Join(missing, ", ") + ". " +
			"In the gateway template's access log settings, choose “JSON (recommended)”, then redeploy its gateways. " +
			"If it already uses that format, check that your collector keeps the JSON as it is."
	}
	return res, nil
}

// nameClients fills in which API key, JWT or mTLS client made a request.
func (s *LogsService) nameClients(entries []accesslog.Entry) {
	names := map[uuid.UUID]map[string]string{}
	for i := range entries {
		e := &entries[i]
		if e.ClientKey == "" || e.RouteID == nil {
			continue
		}
		byKey, known := names[*e.RouteID]
		if !known {
			byKey = map[string]string{}
			if list, err := s.attachments.ListByRouteID(*e.RouteID); err == nil {
				for _, a := range list {
					if a.Client != nil {
						byKey[a.ClientID.String()[:8]] = a.Client.Name
					}
				}
			}
			names[*e.RouteID] = byKey
		}
		if e.ClientName = byKey[e.ClientKey]; e.ClientName == "" {
			e.ClientName = "Removed client " + e.ClientKey
		}
	}
}

func logsTimes(req LogsRequest, now time.Time) (start, end time.Time, err error) {
	if req.Start != nil || req.End != nil {
		if req.Start == nil || req.End == nil {
			return start, end, fmt.Errorf("%w: start and end are needed together", ErrInvalidLogsRequest)
		}
		if !req.End.After(*req.Start) || req.Start.Unix() <= 0 {
			return start, end, fmt.Errorf("%w: end must be after start", ErrInvalidLogsRequest)
		}
		if req.End.Sub(*req.Start) > accesslog.MaxRange {
			return start, end, fmt.Errorf("%w: at most 7 days can be searched at once", ErrInvalidLogsRequest)
		}
		return *req.Start, *req.End, nil
	}
	spans := map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": accesslog.MaxRange}
	d, ok := spans[req.Range]
	if !ok {
		return start, end, fmt.Errorf("%w: range must be 15m, 1h, 6h, 24h or 7d", ErrInvalidLogsRequest)
	}
	return now.Add(-d), now, nil
}

// logsSetupIssue explains why a template's gateways have no logs to show. No
// setting, or a JSON format without fields, means Envoy Gateway's own format.
func logsSetupIssue(c *models.TelemetryAccessLogConfig) string {
	switch {
	case c == nil:
		return ""
	case c.Format.Type == "disabled":
		return LogsIssueDisabled
	case c.Sink.Type == "otel":
		return LogsIssueOpenTelemetry
	case c.Format.Type == "text":
		return LogsIssueText
	case len(c.Format.JSON) == 0:
		return ""
	}
	// Without these, a request can't be attributed to a route or domain.
	if !strings.Contains(c.Format.JSON["route_name"], "ROUTE_NAME") || !strings.Contains(strings.ToUpper(c.Format.JSON[":authority"]), ":AUTHORITY") ||
		c.Format.JSON["response_code"] == "" {
		return LogsIssueMissingFields
	}
	return ""
}

func notFoundAs(err, notFound error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return notFound
	}
	return err
}
