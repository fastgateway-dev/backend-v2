package main

import (
	"context"
	_ "embed"
	"log"
	"os/signal"
	"syscall"
	"time"

	approvalpkg "github.com/fastgateway-dev/backend-v2/internal/approval"
	"github.com/fastgateway-dev/backend-v2/internal/certdist"
	"github.com/fastgateway-dev/backend-v2/internal/cluster"
	"github.com/fastgateway-dev/backend-v2/internal/config"
	"github.com/fastgateway-dev/backend-v2/internal/database"
	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/leaderlock"
	"github.com/fastgateway-dev/backend-v2/internal/middleware"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/fastgateway-dev/backend-v2/internal/proxyjwt"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/fastgateway-dev/backend-v2/internal/services/clients"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

//go:embed openapi.yaml
var openapiSpec []byte

func main() {
	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	// Shutdown context: cancelled on SIGINT/SIGTERM. Threaded through to
	// every background controller goroutine started below (the leader-lock
	// gate and the certificate distributor) so they stop cleanly on shutdown
	// instead of being killed mid-reconcile; main() itself blocks on
	// <-ctx.Done() at the very end in place of the old signal-channel wait.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Set Gin mode
	if cfg.LogLevel == "debug" {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	// Run database migrations
	if err := database.RunMigrations(cfg.BuildDatabaseURL()); err != nil {
		log.Fatalf("Failed to run migrations: %v", err)
	}

	// Connect to database
	db, err := database.Connect(cfg.BuildDatabaseURL())
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}

	// Initialize repositories
	userRepo := repository.NewUserRepository(db)
	apiTokenRepo := repository.NewAPITokenRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	teamRepo := repository.NewTeamRepository(db)
	domainRepo := repository.NewDomainRepository(db)
	routeRepo := repository.NewRouteRepository(db)
	approvalRepo := repository.NewUnifiedApprovalRepository(db)
	approvalPolicyRepo := repository.NewApprovalPolicyRepository(db)
	auditLogRepo := repository.NewAuditLogRepository(db)
	domainTemplateRepo := repository.NewDomainTemplateRepository(db)
	projectNamespaceRepo := repository.NewProjectNamespaceRepository(db)
	securityPolicyRepo := repository.NewSecurityPolicyRepository(db)
	backendTrafficPolicyRepo := repository.NewBackendTrafficPolicyRepository(db)
	envoyExtensionPolicyRepo := repository.NewEnvoyExtensionPolicyRepository(db)
	wafPolicyRepo := repository.NewWafPolicyRepository(db)
	clientRepo := repository.NewClientRepository(db)
	clientIPRepo := repository.NewClientIPRepository(db)
	clientHeaderRepo := repository.NewClientHeaderRepository(db)
	clientAttachmentRepo := repository.NewClientAttachmentRepository(db)
	domainSettingsRepo := repository.NewDomainSettingsRepository(db)
	presetRepo := repository.NewPresetRepository(db)
	ssoConfigRepo := repository.NewSSOConfigRepository(db)
	systemSettingsRepo := repository.NewSystemSettingsRepository(db)
	emailInviteRepo := repository.NewTeamEmailInviteRepository(db)
	commentRepo := repository.NewCommentRepository(db)
	notificationRepo := repository.NewNotificationRepository(db)
	routeVersionRepo := repository.NewRouteVersionRepository(db)
	approvalStageReviewRepo := repository.NewApprovalStageReviewRepository(db)
	dnsProviderCredentialRepo := repository.NewDNSProviderCredentialRepository(db)
	certificateIssuerRepo := repository.NewCertificateIssuerRepository(db)
	issuerProjectGrantRepo := repository.NewIssuerProjectGrantRepository(db)
	managedCertRepo := repository.NewManagedCertificateRepository(db)
	domainDNSRecordRepo := repository.NewDomainDNSRecordRepository(db)
	dnsHostedZoneRepo := repository.NewDNSHostedZoneRepository(db)

	// Initialize services.
	//
	// Phase 2E: every dependency below arrives at construction. Task 7
	// removed the last three setters (SetKubernetesService) by replacing the
	// 58-method Kubernetes interface with the role interfaces in
	// internal/services/k8s_roles.go; each service is handed only the roles
	// it calls.
	systemSettingsService := services.NewSystemSettingsService(systemSettingsRepo, cfg)

	// ForceSSOPolicy is the force-SSO decision extracted out of SSOService so
	// that AuthService can depend on it without depending on SSOService --
	// SSOService needs AuthService as its TokenIssuer, which would otherwise
	// be a construction cycle. It needs only the SSO config repository, so it
	// can be built before either service and both dependencies stay required.
	ssoForcePolicy := services.NewForceSSOPolicy(ssoConfigRepo)
	// One verifier for the whole process: it caches the proxies' keys and
	// limits how often they are fetched.
	proxyVerifier := proxyjwt.NewVerifier()
	proxyAuthenticator := services.NewProxyJWTAuthenticator(ssoConfigRepo, proxyVerifier)
	authService := services.NewAuthService(services.AuthServiceDeps{
		UserRepo:      userRepo,
		APITokenRepo:  apiTokenRepo,
		Config:        cfg,
		SSO:           ssoForcePolicy,
		Settings:      systemSettingsService,
		ProxySessions: proxyAuthenticator,
	})
	signInAccounts := services.NewSignInAccounts(userRepo, teamRepo, emailInviteRepo)
	proxyJWTService := services.NewProxyJWTService(proxyAuthenticator, signInAccounts, authService)
	signInSettingsService := services.NewSignInSettingsService(ssoConfigRepo, userRepo, proxyVerifier)
	ssoService := services.NewSSOService(services.SSOServiceDeps{
		SSOConfigRepo: ssoConfigRepo,
		UserRepo:      userRepo,
		Accounts:      signInAccounts,
		Config:        cfg,
		Tokens:        authService,
		Settings:      systemSettingsService,
	})
	userService := services.NewUserService(userRepo)

	// Seed default admin user (hashes password at runtime)
	if err := userService.SeedDefaultAdmin(cfg.AdminUsername, cfg.AdminPassword, cfg.AdminEmail); err != nil {
		log.Fatalf("Failed to seed default admin user: %v", err)
	}
	// ProjectService and the cluster client need each other: the client reads
	// a project's connection details through cluster.ProjectCredentials, and
	// ProjectService validates a cluster's prerequisites through
	// services.Preflight. lazyProjectCredentials (bottom of this file) orders
	// the two constructions, the same way the RouteUpdaterFunc closure below
	// orders RouteService and RouteVersionService. cluster.Client only calls
	// its credential source per request, never at construction.
	var projectService *services.ProjectService
	k8sService := cluster.New(lazyProjectCredentials{
		get: func() cluster.ProjectCredentials { return projectService },
	})
	projectService = services.NewProjectService(services.ProjectServiceDeps{
		ProjectRepo:        projectRepo,
		ApprovalPolicyRepo: approvalPolicyRepo,
		PresetRepo:         presetRepo,
		Config:             cfg,
		K8sPreflight:       k8sService,
	})
	presetService := services.NewPresetService(presetRepo)
	teamService := services.NewTeamService(teamRepo, userRepo, presetRepo)
	aiService := services.NewAIService(cfg)
	// Cluster version detection feeds the version-derived capabilities.
	projectVersionService := services.NewProjectVersionService(services.ProjectVersionServiceDeps{K8s: k8sService})
	capabilityService := services.NewCapabilityService(projectVersionService)
	dynamicModules := services.NewDynamicModules(services.DynamicModulesDeps{
		Repo:         repository.NewDynamicModuleRepository(db),
		TemplateRepo: domainTemplateRepo,
		K8sGateways:  k8sService,
		K8sPolicies:  k8sService,
		Capabilities: capabilityService,
		Checker:      modulecheck.New(),
	})
	domainTemplateService := services.NewDomainTemplateService(domainTemplateRepo, projectRepo, domainRepo, k8sService, aiService, dynamicModules)
	domainService := services.NewDomainService(services.DomainServiceDeps{
		Modules:              dynamicModules,
		DomainRepo:           domainRepo,
		ProjectRepo:          projectRepo,
		DomainTemplateRepo:   domainTemplateRepo,
		K8sGateways:          k8sService,
		K8sSecrets:           k8sService,
		K8sBackends:          k8sService,
		K8sPolicies:          k8sService,
		K8sRefGrants:         k8sService,
		SettingsRepo:         domainSettingsRepo,
		ClientAttachmentRepo: clientAttachmentRepo,
		BtpRepo:              backendTrafficPolicyRepo,
		ExtPolicyRepo:        envoyExtensionPolicyRepo,
		ProjectNamespaceRepo: projectNamespaceRepo,
		DtService:            domainTemplateService,
		AiService:            aiService,
		ManagedCertLookup:    managedCertRepo,
	})
	wafConfig := routeplan.WAFConfig{Image: cfg.WAFImage, Tag: cfg.WAFTag}

	// Approval engine: the single owner of stage planning and traversal for
	// every approvable entity type. Every dependency is required --
	// approvalpkg.New panics on a nil one rather than degrading silently.
	// It is built before its completers so each of them can take it as a
	// required constructor parameter; Register runs once they all exist.
	approvalEngine := approvalpkg.New(approvalRepo, approvalStageReviewRepo, approvalPolicyRepo, teamRepo, projectRepo)

	// RouteService and RouteVersionService need each other: a deploy records
	// a version snapshot, and a rollback resubmits a stored config through
	// RouteService.Update. Both dependencies are required constructor
	// parameters; the closure below is what orders the two constructions,
	// and routeService is assigned on the statement immediately after
	// NewRouteVersionService returns, long before any request can run it.
	var routeService *services.RouteService
	routeVersionService := services.NewRouteVersionService(services.RouteVersionServiceDeps{
		VersionRepo:              routeVersionRepo,
		RouteRepo:                routeRepo,
		SecurityPolicyRepo:       securityPolicyRepo,
		BackendTrafficPolicyRepo: backendTrafficPolicyRepo,
		EnvoyExtensionPolicyRepo: envoyExtensionPolicyRepo,
		WafPolicyRepo:            wafPolicyRepo,
		RouteUpdater: services.RouteUpdaterFunc(
			func(routeID uuid.UUID, input *services.UpdateRouteInput, submittedBy uuid.UUID) (*models.Route, error) {
				return routeService.Update(routeID, input, submittedBy)
			}),
	})
	streamRepo := repository.NewStreamRepository(db)
	routeService = services.NewRouteService(services.RouteServiceDeps{
		RouteRepo:                routeRepo,
		ApprovalRepo:             approvalRepo,
		PolicyRepo:               approvalPolicyRepo,
		DomainRepo:               domainRepo,
		TeamRepo:                 teamRepo,
		ProjectNamespaceRepo:     projectNamespaceRepo,
		SecurityPolicyRepo:       securityPolicyRepo,
		BackendTrafficPolicyRepo: backendTrafficPolicyRepo,
		EnvoyExtensionPolicyRepo: envoyExtensionPolicyRepo,
		WafPolicyRepo:            wafPolicyRepo,
		ClientAttachmentRepo:     clientAttachmentRepo,
		ClientIPRepo:             clientIPRepo,
		ClientHeaderRepo:         clientHeaderRepo,
		ClientRepo:               clientRepo,
		ProjectRepo:              projectRepo,
		WafConfig:                wafConfig,
		Domains:                  domainService,
		RouteVersions:            routeVersionService,
		Approvals:                approvalEngine,
		K8sRoutes:                k8sService,
		K8sPolicies:              k8sService,
		K8sBackends:              k8sService,
		K8sBackendReaper:         k8sService,
		K8sSecrets:               k8sService,
		K8sAPIKeys:               k8sService,
		K8sRefGrants:             k8sService,
		Streams:                  streamRepo,
		K8sL4Routes:              k8sService,
		Capabilities:             capabilityService,
		Modules:                  dynamicModules,
	})
	approvalService := services.NewApprovalService(services.ApprovalServiceDeps{
		ApprovalRepo:             approvalRepo,
		PolicyRepo:               approvalPolicyRepo,
		RouteRepo:                routeRepo,
		DomainRepo:               domainRepo,
		BackendTrafficPolicyRepo: backendTrafficPolicyRepo,
		WafConfig:                wafConfig,
		Capabilities:             capabilityService,
		Approvals:                approvalEngine,
		Streams:                  streamRepo,
		L4Manifests:              routeService,
	})
	auditService := services.NewAuditService(auditLogRepo)
	clientService := clients.NewClientService(clients.ClientServiceDeps{
		ClientRepo:           clientRepo,
		ClientIPRepo:         clientIPRepo,
		ClientHeaderRepo:     clientHeaderRepo,
		TeamRepo:             teamRepo,
		ClientAttachmentRepo: clientAttachmentRepo,
		RouteRepo:            routeRepo,
		K8sSecrets:           k8sService,
		K8sAPIKeys:           k8sService,
	})
	clientAttachmentService := clients.NewClientAttachmentService(clients.ClientAttachmentServiceDeps{
		AttachmentRepo:     clientAttachmentRepo,
		ApprovalRepo:       approvalRepo,
		ClientRepo:         clientRepo,
		RouteRepo:          routeRepo,
		DomainRepo:         domainRepo,
		ProjectRepo:        projectRepo,
		DomainSettingsRepo: domainSettingsRepo,
		Approvals:          approvalEngine,
	})

	// Registration genuinely happens after all the completers exist.
	approvalEngine.Register(models.ApprovalEntityRoute, routeService)
	approvalEngine.Register(models.ApprovalEntityClientAttachment, clientAttachmentService)

	projectNamespaceService := services.NewProjectNamespaceService(projectNamespaceRepo, projectRepo, domainRepo, k8sService, k8sService)

	// Initialize email invite service
	emailInviteService := services.NewTeamEmailInviteService(
		emailInviteRepo,
		userRepo,
		teamRepo,
	)

	// Initialize comment and notification services
	commentService := services.NewCommentService(commentRepo, notificationRepo, approvalRepo, teamRepo)
	notificationService := services.NewNotificationService(notificationRepo)

	// Initialize middleware
	authMiddleware := middleware.NewAuthMiddleware(authService)
	permChecker := middleware.NewPermissionChecker(projectRepo, teamRepo)

	// Initialize handlers
	authHandler := handlers.NewAuthHandler(authService, auditService)
	signInHandler := handlers.NewSignInHandler(proxyJWTService, signInSettingsService, auditService)
	userHandler := handlers.NewUserHandler(userService, auditService)
	projectHandler := handlers.NewProjectHandler(projectService, auditService, k8sService, capabilityService)
	metricsService := services.NewMetricsService(projectRepo, routeRepo, domainRepo, cfg)
	metricsService.SetStreamRepo(streamRepo)
	metricsHandler := handlers.NewMetricsHandler(metricsService)
	logsHandler := handlers.NewLogsHandler(
		services.NewLogsService(projectRepo, routeRepo, domainRepo, domainTemplateRepo, clientAttachmentRepo, cfg),
		permChecker, auditService)
	topologyService := services.NewTopologyService(
		domainRepo,
		routeRepo,
		clientAttachmentRepo,
		clientRepo,
		clientIPRepo,
		securityPolicyRepo,
		wafPolicyRepo,
		backendTrafficPolicyRepo,
		teamRepo,
		domainTemplateRepo,
	)
	topologyHandler := handlers.NewTopologyHandler(topologyService)
	openapiImportService := services.NewOpenAPIImportService()
	openapiImportHandler := handlers.NewOpenAPIImportHandler(openapiImportService)
	teamHandler := handlers.NewTeamHandler(teamService, permChecker, auditService, emailInviteService)
	domainTemplateHandler := handlers.NewDomainTemplateHandler(domainTemplateService, auditService, domainTemplateService)
	dynamicModuleHandler := handlers.NewDynamicModuleHandler(dynamicModules, domainTemplateService, auditService)
	domainHandler := handlers.NewDomainHandler(domainService, auditService, permChecker, domainService)
	streamService := services.NewStreamService(streamRepo, domainTemplateRepo, routeRepo, k8sService, projectNamespaceRepo)
	streamService.SetPortSources(streamRepo, domainRepo)
	streamService.SetCapabilities(capabilityService)
	domainService.SetCapabilities(capabilityService)
	// Route L4 create/update, domain create (merged template) and template
	// capability enablement all enforce the same (transport, port) collision
	// rules; wire their sources now that the repos and StreamService exist.
	routeService.SetL4PortChecker(streamService)
	domainService.SetStreamPorts(streamRepo)
	domainTemplateService.SetPortSources(streamRepo, domainRepo)
	domainEntrypointService := services.NewDomainEntrypointService(services.DomainEntrypointServiceDeps{
		Domains:   domainRepo,
		Templates: domainTemplateRepo,
		Gateways:  k8sService,
	})
	domainEntrypointHandler := handlers.NewDomainEntrypointHandler(domainEntrypointService)
	streamViewService := services.NewStreamViewService(services.StreamViewServiceDeps{
		Streams:   streamRepo,
		Templates: domainTemplateRepo,
		Domains:   domainRepo,
		Gateways:  k8sService,
	})
	streamHandler := handlers.NewStreamHandler(streamService, streamViewService, auditService, permChecker)
	routeHandler := handlers.NewRouteHandler(routeService, auditService, permChecker)
	routeVersionHandler := handlers.NewRouteVersionHandler(routeVersionService, auditService)
	approvalPolicyService := services.NewApprovalPolicyService(approvalPolicyRepo)
	approvalHandler := handlers.NewApprovalHandler(approvalService, auditService)
	approvalPolicyHandler := handlers.NewApprovalPolicyHandler(approvalPolicyService)
	auditHandler := handlers.NewAuditHandler(auditService)
	k8sHandler := handlers.NewKubernetesHandler(k8sService)
	clientHandler := handlers.NewClientHandler(clientService, auditService, permChecker)
	clientAttachmentHandler := handlers.NewClientAttachmentHandler(clientAttachmentService, clientService, auditService, routeService, permChecker)
	projectNamespaceHandler := handlers.NewProjectNamespaceHandler(projectNamespaceService, auditService, permChecker)
	projectVersionHandler := handlers.NewProjectVersionHandler(projectVersionService)
	presetHandler := handlers.NewPresetHandler(presetService, auditService)
	commentHandler := handlers.NewCommentHandler(commentService)
	notificationHandler := handlers.NewNotificationHandler(notificationService)
	dnsCredentialService := services.NewDNSCredentialService(services.DNSCredentialServiceDeps{
		Repo:       dnsProviderCredentialRepo,
		IssuerRepo: certificateIssuerRepo,
		Config:     cfg,
		ZoneRepo:   dnsHostedZoneRepo,
	})
	dnsCredentialHandler := handlers.NewDNSCredentialHandler(dnsCredentialService)
	dnsHostedZoneService := services.NewDNSHostedZoneService(dnsHostedZoneRepo, domainDNSRecordRepo, dnsCredentialService)
	dnsHostedZoneHandler := handlers.NewDNSHostedZoneHandler(dnsHostedZoneService)

	// Initialize certificate issuer service + handler, and the managed
	// certificate service + handler that depends on the same control-plane
	// client. The control-plane client this depends on is only available
	// when the API server is actually running in-cluster (it talks to the
	// control-plane namespace via the in-cluster Kubernetes API), so outside
	// a cluster both handlers stay nil and setupRouter skips registering
	// their routes rather than failing to boot.
	var certificateIssuerHandler *handlers.CertificateIssuerHandler
	var managedCertHandler *handlers.ManagedCertificateHandler
	var clientCertificateHandler *handlers.ClientCertificateHandler
	var dnsRecordHandler *handlers.DNSRecordHandler
	if services.IsRunningInCluster() {
		cpDyn, err := cluster.InClusterDynamicClient()
		if err != nil {
			log.Fatalf("Failed to build control-plane client: %v", err)
		}
		controlPlane := cluster.NewControlPlaneClient(cpDyn, cfg.ControlPlaneNamespace)
		certificateIssuerService := services.NewCertificateIssuerService(services.CertificateIssuerServiceDeps{
			Repo: certificateIssuerRepo, DNSCreds: dnsCredentialService, ControlPlane: controlPlane, Config: cfg, ManagedCertRepo: managedCertRepo,
		})
		certificateIssuerHandler = handlers.NewCertificateIssuerHandler(certificateIssuerService)

		// DNS record management: dnsRecordService needs the same
		// control-plane client as the certificate services above, so it is
		// built here rather than unconditionally -- outside a cluster the DNS
		// record handler stays nil and setupRouter skips registering its
		// routes, same as the certificate handlers.
		dnsRecordService := services.NewDNSRecordService(services.DNSRecordServiceDeps{
			Repo: domainDNSRecordRepo, DomainRepo: domainRepo, ZoneRepo: dnsHostedZoneRepo, Creds: dnsCredentialService, Gateways: k8sService,
		})
		dnsRecordHandler = handlers.NewDNSRecordHandler(dnsRecordService, permChecker, auditService)

		// Task 10: wire the optional DNS-enable-at-create dependency now that
		// dnsRecordService exists. domainService was built unconditionally
		// above (before this in-cluster block), so it cannot receive this
		// through DomainServiceDeps; SetDNSRecords is the documented
		// exception (see its doc comment on DomainService).
		domainService.SetDNSRecords(dnsRecordService)

		// certDistRepo is constructed here (before managedCertService) so it
		// can be passed to ManagedCertificateService as its DistRepo dep
		// (Task 6: distribution status + resync) as well as to the certdist
		// distributor below.
		certDistRepo := repository.NewCertificateDistributionRepository(db)
		certExportGrantRepo := repository.NewCertificateExportGrantRepository(db)
		managedCertService := services.NewManagedCertificateService(services.ManagedCertificateServiceDeps{
			Repo:            managedCertRepo,
			IssuerRepo:      certificateIssuerRepo,
			GrantRepo:       issuerProjectGrantRepo,
			ProjectRepo:     projectRepo,
			ControlPlane:    controlPlane,
			Approvals:       approvalEngine,
			Config:          cfg,
			DistRepo:        certDistRepo,
			DomainRepo:      domainRepo,
			ClientRepo:      clientRepo,
			TenantSecrets:   k8sService,
			ExportGrantRepo: certExportGrantRepo,
			Capabilities:    capabilityService,
		})
		managedCertHandler = handlers.NewManagedCertificateHandler(managedCertService, permChecker, auditService)
		approvalEngine.Register(models.ApprovalEntityCertificate, managedCertService)

		// ClientCertificateService (Task 8: attach/detach a managed client
		// certificate onto a Client's mTLS config) needs the same
		// control-plane client as managedCertService above -- it reads the
		// issuer's CA Secret to derive the client's MTLSCAPem. It is its own
		// service (not another ClientService method) precisely so this
		// in-cluster dependency stays contained here instead of leaking into
		// ClientService's constructor. It does NOT re-apply anything to the
		// cluster itself: AttachCertificate/DetachCertificate only write the
		// client row, and the CA Secret + ClientTrafficPolicy materialize at
		// the next domain deploy (route_deploy_clients.go), exactly like the
		// existing UpdateClientMTLS.
		clientCertificateService := clients.NewClientCertificateService(clients.ClientCertificateServiceDeps{
			ClientRepo: clientRepo,
			CertRepo:   managedCertRepo,
			IssuerRepo: certificateIssuerRepo,
			TeamRepo:   teamRepo,
			CAReader:   controlPlane,
		})
		clientCertificateHandler = handlers.NewClientCertificateHandler(clientCertificateService, clientService, auditService, permChecker)

		// Phase 3a certificate distribution controller: pushes each
		// project's issued leaf certificates into its own tenant cluster on
		// a recurring basis and self-heals drift. It must run on exactly one
		// replica at a time; leaderlock.PostgresGate decides that with a
		// Postgres session-level advisory lock rather than
		// client-go/leaderelection, since nothing else here needs a
		// Kubernetes Lease object. notifyCh is nil -- this ships the ticker
		// path only (Task 5 Step 3); LISTEN/NOTIFY is a latency
		// optimization on top of it, not required for correctness, and
		// wiring it up would mean threading a new dependency into
		// ManagedCertificateService purely to emit NOTIFY, which isn't a
		// small change. See task-5-report.md.
		sqlDB, err := db.DB()
		if err != nil {
			log.Fatalf("Failed to get underlying sql.DB for cert distributor leader lock: %v", err)
		}
		certDistGate := leaderlock.New(sqlDB, leaderlock.CertDistributorLockKey, 10*time.Second)
		distributor := certdist.New(certdist.Deps{
			Gate:         certDistGate,
			Lister:       managedCertRepo,
			DistRepo:     certDistRepo,
			Source:       &certdist.ControlPlaneSourceReader{ControlPlane: controlPlane},
			TenantWriter: k8sService,
			CertUpdater:  &certdist.ManagedCertUpdater{Repo: managedCertRepo},
			Config:       cfg,
		})
		go certDistGate.Run(ctx)
		go distributor.Run(ctx, cfg.CertDistributorInterval, nil)
	} else {
		log.Printf("WARNING: not running in-cluster; certificate-issuer and managed-certificate routes disabled (no control-plane client)")
	}

	// Initialize issuer-project grant service + handler. Unlike
	// certificateIssuerHandler above, grants are pure DB (no control-plane
	// dependency), so this is constructed unconditionally -- its routes are
	// registered as /:issuerId/grants sub-routes inside the same nil-guarded
	// /certificates/issuers group, so they only actually mount when that
	// group does.
	issuerGrantService := services.NewIssuerGrantService(services.IssuerGrantServiceDeps{
		GrantRepo: issuerProjectGrantRepo, IssuerRepo: certificateIssuerRepo, ProjectRepo: projectRepo, ManagedCertRepo: managedCertRepo,
	})
	issuerGrantHandler := handlers.NewIssuerGrantHandler(issuerGrantService)

	// Initialize SSO handler
	frontendURL := ""
	if len(cfg.CORSAllowedOrigins) > 0 {
		frontendURL = cfg.CORSAllowedOrigins[0]
	}
	ssoHandler := handlers.NewSSOHandler(ssoService, systemSettingsService, auditService, frontendURL)

	// Initialize AI handler
	aiHandler := handlers.NewAIHandler(aiService, approvalService, domainService)

	// Initialize system settings handler
	systemSettingsHandler := handlers.NewSystemSettingsHandler(systemSettingsService)

	// Initialize docs handler
	docsHandler := handlers.NewDocsHandler(openapiSpec)

	// Initialize permission handler
	permissionHandler := handlers.NewPermissionHandler(permChecker)

	// Setup router
	router := setupRouter(RouterDeps{
		AuthMiddleware:            authMiddleware,
		PermChecker:               permChecker,
		AuthHandler:               authHandler,
		SignInHandler:             signInHandler,
		SSOHandler:                ssoHandler,
		DocsHandler:               docsHandler,
		UserHandler:               userHandler,
		SystemSettingsHandler:     systemSettingsHandler,
		TeamHandler:               teamHandler,
		ClientHandler:             clientHandler,
		ClientAttachmentHandler:   clientAttachmentHandler,
		AIHandler:                 aiHandler,
		ProjectHandler:            projectHandler,
		MetricsHandler:            metricsHandler,
		LogsHandler:               logsHandler,
		ProjectVersionHandler:     projectVersionHandler,
		PermissionHandler:         permissionHandler,
		PresetHandler:             presetHandler,
		DomainTemplateHandler:     domainTemplateHandler,
		DynamicModuleHandler:      dynamicModuleHandler,
		ProjectNamespaceHandler:   projectNamespaceHandler,
		DomainHandler:             domainHandler,
		DomainEntrypointHandler:   domainEntrypointHandler,
		DomainScope:               middleware.RequireDomainScope(domainRepo, routeRepo, clientAttachmentRepo),
		TemplateScope:             middleware.RequireTemplateScope(domainTemplateRepo),
		NamespaceScope:            middleware.RequireNamespaceScope(projectNamespaceRepo),
		PresetScope:               middleware.RequirePresetScope(presetRepo),
		ApprovalScope:             middleware.RequireApprovalScope(approvalRepo),
		StreamHandler:             streamHandler,
		TopologyHandler:           topologyHandler,
		OpenAPIImportHandler:      openapiImportHandler,
		RouteHandler:              routeHandler,
		RouteVersionHandler:       routeVersionHandler,
		ApprovalHandler:           approvalHandler,
		CommentHandler:            commentHandler,
		ApprovalPolicyHandler:     approvalPolicyHandler,
		K8sHandler:                k8sHandler,
		AuditHandler:              auditHandler,
		NotificationHandler:       notificationHandler,
		DNSCredentialHandler:      dnsCredentialHandler,
		DNSHostedZoneHandler:      dnsHostedZoneHandler,
		CertificateIssuerHandler:  certificateIssuerHandler,
		IssuerGrantHandler:        issuerGrantHandler,
		ManagedCertificateHandler: managedCertHandler,
		ClientCertificateHandler:  clientCertificateHandler,
		DNSRecordHandler:          dnsRecordHandler,
	})

	// Re-apply every stream's Gateway from its port claims so streams created
	// before they owned their Gateway converge. One-shot; idempotent.
	go func() {
		if err := streamService.ReconcileGateways(ctx); err != nil {
			log.Printf("WARNING: stream gateway reconcile failed: %v", err)
			return
		}
		log.Printf("Stream gateway reconcile complete")
	}()

	// Start server
	go func() {
		log.Printf("Starting server on port %s", cfg.APIPort)
		if err := router.Run(":" + cfg.APIPort); err != nil {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	// Graceful shutdown: block until SIGINT/SIGTERM cancels ctx (see the
	// signal.NotifyContext call above). Graceful HTTP shutdown of the
	// router.Run goroutine above is out of scope here; this only ensures
	// main() -- and every goroutine sharing ctx -- exits cleanly instead of
	// the process just dying.
	<-ctx.Done()

	log.Println("Shutting down server...")
}

// RouterDeps bundles every handler, middleware instance, and permission
// checker that setupRouter wires onto the returned *gin.Engine. It exists so
// route registration -- previously inline in main(), built straight from the
// database-backed dependency graph -- is reachable from a test (see
// router_test.go's TestRouteSpecParity) without constructing a real
// database connection, repositories, or services.
type RouterDeps struct {
	AuthMiddleware *middleware.AuthMiddleware
	PermChecker    *middleware.PermissionChecker
	// DomainScope checks that :domainId, :routeId and :attachmentId in a
	// domain-scoped path belong to the project (middleware.RequireDomainScope).
	DomainScope gin.HandlerFunc
	// These check that the resource ID in a path belongs to the project
	// (internal/middleware/project_scope.go).
	TemplateScope  gin.HandlerFunc
	NamespaceScope gin.HandlerFunc
	PresetScope    gin.HandlerFunc
	ApprovalScope  gin.HandlerFunc

	AuthHandler               *handlers.AuthHandler
	SignInHandler             *handlers.SignInHandler
	SSOHandler                *handlers.SSOHandler
	DocsHandler               *handlers.DocsHandler
	UserHandler               *handlers.UserHandler
	SystemSettingsHandler     *handlers.SystemSettingsHandler
	TeamHandler               *handlers.TeamHandler
	ClientHandler             *handlers.ClientHandler
	ClientAttachmentHandler   *handlers.ClientAttachmentHandler
	AIHandler                 *handlers.AIHandler
	ProjectHandler            *handlers.ProjectHandler
	MetricsHandler            *handlers.MetricsHandler
	LogsHandler               *handlers.LogsHandler
	ProjectVersionHandler     *handlers.ProjectVersionHandler
	PermissionHandler         *handlers.PermissionHandler
	PresetHandler             *handlers.PresetHandler
	DomainTemplateHandler     *handlers.DomainTemplateHandler
	DynamicModuleHandler      *handlers.DynamicModuleHandler
	ProjectNamespaceHandler   *handlers.ProjectNamespaceHandler
	DomainHandler             *handlers.DomainHandler
	DomainEntrypointHandler   *handlers.DomainEntrypointHandler
	StreamHandler             *handlers.StreamHandler
	TopologyHandler           *handlers.TopologyHandler
	OpenAPIImportHandler      *handlers.OpenAPIImportHandler
	RouteHandler              *handlers.RouteHandler
	RouteVersionHandler       *handlers.RouteVersionHandler
	ApprovalHandler           *handlers.ApprovalHandler
	CommentHandler            *handlers.CommentHandler
	ApprovalPolicyHandler     *handlers.ApprovalPolicyHandler
	K8sHandler                *handlers.KubernetesHandler
	AuditHandler              *handlers.AuditHandler
	NotificationHandler       *handlers.NotificationHandler
	DNSCredentialHandler      *handlers.DNSCredentialHandler
	DNSHostedZoneHandler      *handlers.DNSHostedZoneHandler
	CertificateIssuerHandler  *handlers.CertificateIssuerHandler
	IssuerGrantHandler        *handlers.IssuerGrantHandler
	ManagedCertificateHandler *handlers.ManagedCertificateHandler
	ClientCertificateHandler  *handlers.ClientCertificateHandler
	DNSRecordHandler          *handlers.DNSRecordHandler
}

// setupRouter registers every route on a fresh *gin.Engine. This is a pure
// move of the route registration that used to live inline in main() (Phase
// 2O Task 7) -- no route was added, removed, renamed, or given different
// middleware/handlers in the move. main() now just supplies a RouterDeps and
// calls this; TestRouteSpecParity calls it directly with test doubles to
// check the registered routes against cmd/server/openapi.yaml without
// standing up a database.
func setupRouter(deps RouterDeps) *gin.Engine {
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(middleware.Logger())
	// Health check
	router.GET("/health", func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "ok"})
	})

	// API v1 routes
	v1 := router.Group("/api/v1")
	{
		// Auth routes (public)
		auth := v1.Group("/auth")
		{
			auth.POST("/login", deps.AuthHandler.Login)
			auth.POST("/proxy-jwt", deps.SignInHandler.ProxyJWT)
			auth.POST("/refresh", deps.AuthHandler.RefreshToken)

			// SSO routes (public - no auth required)
			sso := auth.Group("/sso")
			{
				sso.GET("/config", deps.SSOHandler.GetPublicConfig)
				sso.GET("/authorize", deps.SSOHandler.Authorize)
				sso.GET("/callback", deps.SSOHandler.Callback)
			}
		}

		// Protected routes
		protected := v1.Group("")
		protected.Use(deps.AuthMiddleware.Authenticate())
		{
			// Auth routes (protected)
			protectedAuth := protected.Group("/auth")
			{
				protectedAuth.POST("/logout", deps.AuthHandler.Logout)
				protectedAuth.GET("/me", deps.AuthHandler.GetCurrentUser)
				protectedAuth.PUT("/password", deps.AuthHandler.ChangePassword)
				protectedAuth.GET("/tokens/capabilities", deps.AuthHandler.GetAPITokenCapabilities)
				protectedAuth.GET("/tokens", deps.AuthHandler.ListAPITokens)
				protectedAuth.POST("/tokens", deps.AuthHandler.CreateAPIToken)
				protectedAuth.DELETE("/tokens/:tokenId", deps.AuthHandler.RevokeAPIToken)
			}

			// Notifications (any authenticated user)
			notifications := protected.Group("/notifications")
			{
				notifications.GET("", deps.NotificationHandler.List)
				notifications.GET("/count", deps.NotificationHandler.CountUnread)
				notifications.PUT("/:notificationId/read", deps.NotificationHandler.MarkAsRead)
				notifications.PUT("/read-all", deps.NotificationHandler.MarkAllAsRead)
			}

			// API Documentation (any authenticated user)
			protected.GET("/docs/openapi.yaml", deps.DocsHandler.GetOpenAPISpec)

			// User management (Owner only)
			users := protected.Group("/users")
			users.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				users.GET("", deps.UserHandler.List)
				users.POST("", deps.UserHandler.Create)
				users.GET("/:userId", deps.UserHandler.Get)
				users.PATCH("/:userId", deps.UserHandler.Update)
				users.DELETE("/:userId", deps.UserHandler.Delete)
			}

			// SSO settings (Owner only)
			ssoSettings := protected.Group("/settings/sso")
			ssoSettings.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				ssoSettings.GET("", deps.SSOHandler.GetConfig)
				ssoSettings.PUT("", deps.SSOHandler.UpdateConfig)
				ssoSettings.DELETE("", deps.SSOHandler.DisableSSO)
			}

			// Sign-in policy and JWT sign-in settings (Owner only)
			signInSettings := protected.Group("/settings/sign-in")
			signInSettings.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				signInSettings.GET("/policy", deps.SignInHandler.GetPolicy)
				signInSettings.PUT("/policy", deps.SignInHandler.UpdatePolicy)
				signInSettings.GET("/jwt", deps.SignInHandler.GetJWT)
				signInSettings.PUT("/jwt", deps.SignInHandler.UpdateJWT)
				signInSettings.POST("/jwt/test", deps.SignInHandler.TestJWT)
			}

			// System audit log: the entries without a project, such as
			// sign-ins and those of deleted projects (Owner only)
			systemAudit := protected.Group("/settings/audit")
			systemAudit.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				systemAudit.GET("", deps.AuditHandler.ListSystem)
				systemAudit.GET("/export", deps.AuditHandler.ExportSystem)
				systemAudit.DELETE("/cleanup", deps.AuditHandler.CleanupSystem)
			}

			// System settings (Owner only)
			systemSettings := protected.Group("/settings/system")
			systemSettings.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				systemSettings.GET("", deps.SystemSettingsHandler.Get)
				systemSettings.PUT("", deps.SystemSettingsHandler.Update)
			}

			// My Teams (any authenticated user)
			protected.GET("/my-teams", deps.TeamHandler.ListMyTeams)

			// Global Teams - list endpoint (Owner or users with project.teams permission)
			// This allows users who can assign teams to projects to see available teams
			protected.GET("/teams", deps.TeamHandler.List)

			// Global Teams - management endpoints (Owner only)
			teams := protected.Group("/teams")
			teams.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				teams.POST("", deps.TeamHandler.Create)
				teams.GET("/:teamId", deps.TeamHandler.Get)
				teams.PATCH("/:teamId", deps.TeamHandler.Update)
				teams.DELETE("/:teamId", deps.TeamHandler.Delete)
				teams.GET("/:teamId/members", deps.TeamHandler.ListMembers)
				teams.POST("/:teamId/members", deps.TeamHandler.AddMember)
				teams.DELETE("/:teamId/members/:userId", deps.TeamHandler.RemoveMember)
				teams.GET("/:teamId/projects", deps.TeamHandler.ListTeamProjects)
				// Team email invites
				teams.POST("/:teamId/members/email", deps.TeamHandler.AddMemberByEmail)
				teams.GET("/:teamId/invites", deps.TeamHandler.ListInvites)
				teams.DELETE("/:teamId/invites/:inviteId", deps.TeamHandler.DeleteInvite)
			}

			// DNS provider credentials (Owner only). Platform-global, not
			// project-scoped -- hence a top-level group rather than nested
			// under /settings. Tasks 6 and 7 add sibling owner-only groups
			// for /certificates/issuers and its /grants sub-routes.
			dnsCreds := protected.Group("/dns/credentials")
			dnsCreds.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				dnsCreds.GET("", deps.DNSCredentialHandler.List)
				dnsCreds.POST("", deps.DNSCredentialHandler.Create)
				dnsCreds.GET("/:dnsCredentialId", deps.DNSCredentialHandler.Get)
				dnsCreds.PATCH("/:dnsCredentialId", deps.DNSCredentialHandler.Update)
				dnsCreds.DELETE("/:dnsCredentialId", deps.DNSCredentialHandler.Delete)
			}

			// DNS hosted zones (Owner only). Platform-global, not
			// project-scoped -- a sibling group to /dns/credentials above.
			// Unconditional like it: this only touches the DB and outbound
			// HTTP to the DNS provider, not Kubernetes, so it isn't
			// cluster-gated.
			dnsZones := protected.Group("/dns/zones")
			dnsZones.Use(deps.AuthMiddleware.RequireRole("owner"))
			{
				dnsZones.GET("", deps.DNSHostedZoneHandler.List)
				dnsZones.POST("", deps.DNSHostedZoneHandler.Create)
				dnsZones.GET("/:hostedZoneId", deps.DNSHostedZoneHandler.Get)
				dnsZones.DELETE("/:hostedZoneId", deps.DNSHostedZoneHandler.Delete)
			}

			// Certificate issuers (Owner only). Platform-global. Registered
			// only when the control-plane client exists (in-cluster); absent
			// in local/dev where cert-manager isn't reachable.
			if deps.CertificateIssuerHandler != nil {
				issuers := protected.Group("/certificates/issuers")
				issuers.Use(deps.AuthMiddleware.RequireRole("owner"))
				{
					issuers.GET("", deps.CertificateIssuerHandler.List)
					issuers.POST("", deps.CertificateIssuerHandler.Create)
					issuers.GET("/:issuerId", deps.CertificateIssuerHandler.Get)
					issuers.DELETE("/:issuerId", deps.CertificateIssuerHandler.Delete)
					issuers.GET("/:issuerId/status", deps.CertificateIssuerHandler.Status)

					// Issuer-project grants (Task 7): which projects an
					// issuer is visible to. Pure DB, no control-plane
					// dependency -- nested here only so the routes sit with
					// the issuer they belong to.
					issuers.GET("/:issuerId/grants", deps.IssuerGrantHandler.List)
					issuers.POST("/:issuerId/grants", deps.IssuerGrantHandler.Grant)
					issuers.DELETE("/:issuerId/grants/:projectId", deps.IssuerGrantHandler.Revoke)
				}
			}

			// Owner-only fleet certificate view: managed certificates across
			// ALL projects, filterable by projectId. A SIBLING to
			// /certificates/issuers above -- gin routes "/certificates" and
			// "/certificates/issuers" distinctly, so this does not nest
			// under or conflict with the issuers group. Nil-guarded like the
			// project-scoped certs group: the handler only exists when the
			// control-plane client is present (in-cluster).
			if deps.ManagedCertificateHandler != nil {
				fleetCerts := protected.Group("/certificates")
				fleetCerts.Use(deps.AuthMiddleware.RequireRole("owner"))
				{
					fleetCerts.GET("", deps.ManagedCertificateHandler.ListFleet)
				}
			}

			// Global Clients (authenticated users)
			clients := protected.Group("/clients")
			{
				clients.GET("", deps.ClientHandler.List)
				clients.POST("", deps.ClientHandler.Create)
				clients.GET("/:clientId", deps.ClientHandler.Get)
				clients.PATCH("/:clientId", deps.ClientHandler.Update)
				clients.DELETE("/:clientId", deps.ClientHandler.Delete)
				clients.GET("/:clientId/ips", deps.ClientHandler.ListIPs)
				clients.POST("/:clientId/ips", deps.ClientHandler.AddIP)
				clients.DELETE("/:clientId/ips/:ipId", deps.ClientHandler.RemoveIP)
				clients.GET("/:clientId/headers", deps.ClientHandler.ListHeaders)
				clients.POST("/:clientId/headers", deps.ClientHandler.AddHeader)
				clients.DELETE("/:clientId/headers/:headerId", deps.ClientHandler.RemoveHeader)
				// Method authorization routes
				clients.PUT("/:clientId/methods", deps.ClientHandler.SetAllowedMethods)
				// API Key routes
				clients.POST("/:clientId/api-key", deps.ClientHandler.GenerateAPIKey)
				clients.DELETE("/:clientId/api-key", deps.ClientHandler.RevokeAPIKey)
				// JWT routes
				clients.POST("/:clientId/jwt", deps.ClientHandler.ConfigureJWT)
				clients.PUT("/:clientId/jwt", deps.ClientHandler.UpdateJWT)
				clients.DELETE("/:clientId/jwt", deps.ClientHandler.RemoveJWT)
				// mTLS routes
				clients.PUT("/:clientId/mtls", deps.ClientHandler.UpdateClientMTLS)
				clients.DELETE("/:clientId/mtls", deps.ClientHandler.DeleteClientMTLS)
				// Managed client certificate attach/detach. Nil-guarded like
				// the fleet-certs and issuers groups above: the handler only
				// exists when running in-cluster (its service needs a
				// control-plane client), so outside a cluster these two
				// routes simply aren't registered rather than panicking on a
				// nil handler.
				if deps.ClientCertificateHandler != nil {
					clients.PUT("/:clientId/certificate", deps.ClientCertificateHandler.AttachCertificate)
					clients.DELETE("/:clientId/certificate", deps.ClientCertificateHandler.DetachCertificate)
					clients.GET("/:clientId/attachable-certificates", deps.ClientCertificateHandler.AttachableCertificates)
				}
				// Client-side attachment routes
				clients.GET("/:clientId/routes", deps.ClientAttachmentHandler.ListClientRoutes)
				clients.POST("/:clientId/routes/attach", deps.ClientAttachmentHandler.AttachFromClient)
			}

			// AI routes
			aiRoutes := protected.Group("/ai")
			{
				aiRoutes.GET("/status", deps.AIHandler.GetStatus)
				aiRoutes.POST("/chat", deps.AIHandler.Chat)
			}

			// Projects
			projects := protected.Group("/projects")
			{
				projects.GET("", deps.ProjectHandler.List)
				projects.POST("", deps.AuthMiddleware.RequireRole("owner"), deps.ProjectHandler.Create)
				// Project root routes. Reads need project access (owner, project
				// admin or a team in the project); changes to the project and
				// calls that use its stored cluster or metrics credentials need
				// owner or project admin, like the rest of the project settings.
				projects.GET("/:projectId", deps.PermChecker.RequireProjectAccess(), deps.ProjectHandler.Get)
				projects.PATCH("/:projectId", deps.PermChecker.RequireAdminAccess(), deps.ProjectHandler.Update)
				projects.DELETE("/:projectId", deps.PermChecker.RequireAdminAccess(), deps.ProjectHandler.Delete)
				projects.POST("/:projectId/test-connection", deps.PermChecker.RequireAdminAccess(), deps.ProjectHandler.TestConnection)
				projects.POST("/:projectId/metrics/test-connection", deps.PermChecker.RequireAdminAccess(), deps.MetricsHandler.TestConnection)
				projects.POST("/:projectId/logs/test-connection", deps.PermChecker.RequireAdminAccess(), deps.LogsHandler.TestConnection)
				projects.GET("/:projectId/capabilities", deps.PermChecker.RequireProjectAccess(), deps.ProjectHandler.GetCapabilities)
				projects.GET("/:projectId/versions", deps.PermChecker.RequireProjectAccess(), deps.ProjectVersionHandler.Get)
				projects.POST("/:projectId/versions/refresh", deps.PermChecker.RequireProjectAccess(), deps.ProjectVersionHandler.Refresh)

				// Project admins (list: project access; add/remove: Owner only)
				projects.GET("/:projectId/admins", deps.PermChecker.RequireProjectAccess(), deps.ProjectHandler.ListAdmins)
				projects.POST("/:projectId/admins", deps.AuthMiddleware.RequireRole("owner"), deps.ProjectHandler.AddAdmin)
				projects.DELETE("/:projectId/admins/:userId", deps.AuthMiddleware.RequireRole("owner"), deps.ProjectHandler.RemoveAdmin)

				// User permissions for a project
				projects.GET("/:projectId/permissions", deps.PermissionHandler.GetPermissions)

				// Project Team Assignments
				// List teams - any project member can view (needed for route creation)
				projects.GET("/:projectId/teams", deps.PermChecker.RequireProjectAccess(), deps.TeamHandler.ListProjectTeams)
				projects.GET("/:projectId/teams/:teamId", deps.PermChecker.RequireProjectAccess(), deps.TeamHandler.GetProjectTeamRole)
				// List only teams the current user is a member of (for route owner selection)
				projects.GET("/:projectId/my-teams", deps.PermChecker.RequireProjectAccess(), deps.TeamHandler.ListMyTeamsInProject)
				// List all unique members across project teams (for @mention autocomplete)
				projects.GET("/:projectId/members", deps.PermChecker.RequireProjectAccess(), deps.TeamHandler.ListProjectMembers)

				// Manage teams - Owner or Project Admin only
				projectTeams := projects.Group("/:projectId/teams")
				projectTeams.Use(deps.PermChecker.RequireTeamAccess())
				{
					projectTeams.POST("", deps.TeamHandler.AssignTeamToProject)
					projectTeams.PATCH("/:teamId", deps.TeamHandler.UpdateTeamPresets)
					projectTeams.DELETE("/:teamId", deps.TeamHandler.RemoveTeamFromProject)
				}

				// Permission Presets (Owner or Project Admin only)
				presets := projects.Group("/:projectId/presets")
				presets.Use(deps.PermChecker.RequireTeamAccess(), deps.PresetScope)
				{
					presets.GET("", deps.PresetHandler.List)
					presets.POST("", deps.PresetHandler.Create)
					presets.GET("/:presetId", deps.PresetHandler.Get)
					presets.PATCH("/:presetId", deps.PresetHandler.Update)
					presets.DELETE("/:presetId", deps.PresetHandler.Delete)
				}

				// Domain Templates - Read access (users who can manage domains can list/view templates)
				domainTemplatesRead := projects.Group("/:projectId/domain-templates")
				domainTemplatesRead.Use(deps.PermChecker.RequireDomainTemplateReadAccess(), deps.TemplateScope)
				{
					domainTemplatesRead.GET("", deps.DomainTemplateHandler.List)
					domainTemplatesRead.GET("/:domainTemplateId", deps.DomainTemplateHandler.Get)
					domainTemplatesRead.GET("/:domainTemplateId/manifests", deps.DomainTemplateHandler.GetManifests)
					domainTemplatesRead.GET("/:domainTemplateId/domains", deps.DomainTemplateHandler.ListDomains)
					domainTemplatesRead.GET("/:domainTemplateId/dynamic-modules", deps.DynamicModuleHandler.List)
					// The entry point a new stream on this template would join.
					domainTemplatesRead.GET("/:domainTemplateId/entrypoint", deps.StreamHandler.GetTemplateEntrypoint)
				}

				// Domain Templates - Write access (Owner or Project Admin only)
				domainTemplatesWrite := projects.Group("/:projectId/domain-templates")
				domainTemplatesWrite.Use(deps.PermChecker.RequireDomainTemplateAccess(), deps.TemplateScope)
				{
					domainTemplatesWrite.POST("", deps.DomainTemplateHandler.Create)
					domainTemplatesWrite.POST("/preview-create", deps.DomainTemplateHandler.PreviewCreate)
					domainTemplatesWrite.PATCH("/:domainTemplateId", deps.DomainTemplateHandler.Update)
					domainTemplatesWrite.DELETE("/:domainTemplateId", deps.DomainTemplateHandler.Delete)
					domainTemplatesWrite.POST("/:domainTemplateId/preview-changes", deps.DomainTemplateHandler.PreviewChanges)
					domainTemplatesWrite.POST("/:domainTemplateId/dynamic-modules/:sha256/stop", deps.DynamicModuleHandler.Stop)
					domainTemplatesWrite.POST("/:domainTemplateId/dynamic-modules/:sha256/allow", deps.DynamicModuleHandler.Allow)
				}

				// Project Namespaces - managed namespaces for cross-namespace routing
				projectNamespaces := projects.Group("/:projectId/namespaces")
				projectNamespaces.Use(deps.PermChecker.RequireProjectAccess(), deps.NamespaceScope)
				{
					projectNamespaces.GET("", deps.ProjectNamespaceHandler.List)
					projectNamespaces.POST("", deps.ProjectNamespaceHandler.Create) // Permission check in handler
					projectNamespaces.GET("/:namespaceId", deps.ProjectNamespaceHandler.Get)
					projectNamespaces.PATCH("/:namespaceId", deps.ProjectNamespaceHandler.Update)                                     // Permission check in handler
					projectNamespaces.DELETE("/:namespaceId", deps.ProjectNamespaceHandler.Delete)                                    // Permission check in handler
					projectNamespaces.POST("/:namespaceId/ensure-reference-grant", deps.ProjectNamespaceHandler.EnsureReferenceGrant) // Permission check in handler
				}

				// Project-wide DNS records list. Aggregates every domain's
				// managed DNS record for the project. Nil-guarded like the
				// per-domain dns-record routes below; the handler enforces
				// canManageDomains, the same permission those routes use.
				if deps.DNSRecordHandler != nil {
					dnsRecords := projects.Group("/:projectId/dns-records")
					dnsRecords.Use(deps.PermChecker.RequireProjectAccess())
					dnsRecords.GET("", deps.DNSRecordHandler.List)
				}

				// L4 Streams (view: any team member, manage: Owner/Project Admin,
				// the same permission Domains use). Registered unconditionally
				// like the other route groups; setupRouter runs with zero-value
				// deps in the route-parity test, so registration must not depend
				// on a handler being non-nil.
				streams := projects.Group("/:projectId/streams")
				streams.Use(deps.PermChecker.RequireProjectAccess())
				{
					streams.GET("", deps.StreamHandler.List)
					streams.POST("", deps.StreamHandler.Create) // Permission check in handler
					streams.GET("/:streamId", deps.StreamHandler.Get)
					streams.PATCH("/:streamId", deps.StreamHandler.Update)  // Permission check in handler
					streams.DELETE("/:streamId", deps.StreamHandler.Delete) // Permission check in handler
					// L4 metrics (connections/rate/throughput); not the HTTP route-metrics path.
					streams.GET("/:streamId/metrics", deps.MetricsHandler.GetStreamMetrics)
					// Read-only entry point: mode, address, who shares it, port map.
					streams.GET("/:streamId/entrypoint", deps.StreamHandler.GetEntrypoint)
					// Read-only manifests: the Gateway plus every live route's YAML.
					streams.GET("/:streamId/yamls", deps.RouteHandler.GetStreamYAMLs)

					// L4 routes of a stream: the stream-scoped counterpart of the
					// domain routes group below. Registered unconditionally for the
					// same zero-value-deps parity reason as the group itself.
					streamRoutes := streams.Group("/:streamId/routes")
					{
						streamRoutes.GET("", deps.RouteHandler.ListByStream)
						streamRoutes.POST("", deps.RouteHandler.CreateForStream)                // Permission check in handler
						streamRoutes.POST("/preview", deps.RouteHandler.PreviewCreateForStream) // Preview create - same validation as create, no write
						streamRoutes.GET("/:routeId", deps.RouteHandler.GetForStream)
						streamRoutes.PUT("/:routeId", deps.RouteHandler.UpdateForStream)    // Permission check in handler
						streamRoutes.DELETE("/:routeId", deps.RouteHandler.DeleteForStream) // Permission check in handler
						streamRoutes.GET("/:routeId/yaml", deps.RouteHandler.GetYAMLForStream)
						streamRoutes.GET("/:routeId/yamls", deps.RouteHandler.GetYAMLsForStream)
						streamRoutes.POST("/:routeId/preview", deps.RouteHandler.PreviewUpdateForStream)
						streamRoutes.GET("/:routeId/preview-delete", deps.RouteHandler.PreviewDeleteForStream)
						streamRoutes.POST("/:routeId/deploy", deps.RouteHandler.DeployForStream) // Deploy to K8s - permission check in handler

						// Version history of an L4 route: the domain route
						// endpoints, guarded so a route of another stream is 404.
						streamRoutes.GET("/:routeId/versions", deps.RouteHandler.ForStreamRoute(deps.RouteVersionHandler.List))
						streamRoutes.GET("/:routeId/versions/:version", deps.RouteHandler.ForStreamRoute(deps.RouteVersionHandler.Get))
						streamRoutes.POST("/:routeId/versions/:version/rollback", deps.RouteHandler.ForStreamRouteWrite(deps.RouteVersionHandler.Rollback))
					}
				}

				// Domains (view: any team member, manage: Owner/Project Admin)
				domains := projects.Group("/:projectId/domains")
				domains.Use(deps.PermChecker.RequireProjectAccess(), deps.DomainScope)
				{
					domains.GET("", deps.DomainHandler.List)
					domains.GET("/tls-secrets", deps.DomainHandler.ListTLSSecrets)
					domains.GET("/available-namespaces", deps.DomainHandler.ListAvailableNamespaces)
					domains.POST("", deps.DomainHandler.Create) // Permission check in handler
					domains.GET("/:domainId", deps.DomainHandler.Get)
					domains.PATCH("/:domainId", deps.DomainHandler.Update)  // Permission check in handler
					domains.DELETE("/:domainId", deps.DomainHandler.Delete) // Permission check in handler
					domains.GET("/:domainId/settings", deps.DomainHandler.GetDomainSettings)
					domains.PUT("/:domainId/settings", deps.DomainHandler.UpdateDomainSettings) // Permission check in handler

					// Managed certificate attach/detach
					domains.PUT("/:domainId/certificate", deps.DomainHandler.AttachCertificate)    // Permission check in handler
					domains.DELETE("/:domainId/certificate", deps.DomainHandler.DetachCertificate) // Permission check in handler

					// mTLS CA management
					domains.POST("/:domainId/settings/mtls/ca", deps.DomainHandler.AddDomainMTLSCA)            // Permission check in handler
					domains.DELETE("/:domainId/settings/mtls/ca/:caId", deps.DomainHandler.RemoveDomainMTLSCA) // Permission check in handler
					domains.GET("/:domainId/yamls", deps.DomainHandler.GetYAMLs)
					domains.GET("/:domainId/entrypoint", deps.DomainEntrypointHandler.Get)
					domains.GET("/:domainId/metrics", deps.MetricsHandler.GetDomainMetrics)
					domains.GET("/:domainId/logs", deps.LogsHandler.GetDomainLogs)
					domains.GET("/:domainId/topology", deps.TopologyHandler.GetDomainTopology)
					domains.POST("/:domainId/import/openapi", deps.OpenAPIImportHandler.Import)
					domains.POST("/:domainId/settings/preview", deps.DomainHandler.PreviewSettingsChanges)
					domains.POST("/preview-create", deps.DomainHandler.PreviewCreate)

					// AI generation under projects/domains
					domainAI := domains.Group("/:domainId/ai")
					{
						domainAI.POST("/generate", deps.AIHandler.Generate)
						domainAI.POST("/review", deps.AIHandler.Review)
					}

					// Domain DNS record (Task 9). Permission checked in
					// handler (canManageDomains), same level as domain
					// settings/certificate/mTLS CA management above.
					// Nil-guarded like the project-scoped certs group below:
					// the handler only exists when the control-plane client
					// is present (in-cluster).
					if deps.DNSRecordHandler != nil {
						dnsRecord := domains.Group("/:domainId/dns-record")
						{
							dnsRecord.GET("", deps.DNSRecordHandler.Get)
							dnsRecord.POST("", deps.DNSRecordHandler.Enable)
							dnsRecord.PUT("", deps.DNSRecordHandler.Update)
							dnsRecord.DELETE("", deps.DNSRecordHandler.Delete)
							dnsRecord.POST("/refresh", deps.DNSRecordHandler.Refresh)
						}
					}

					// Routes (view: any team member, create: Owner/Admin/Editor)
					routes := domains.Group("/:domainId/routes")
					{
						routes.GET("", deps.RouteHandler.List)
						routes.POST("", deps.RouteHandler.Create)                         // Permission check in handler
						routes.POST("/preview", deps.RouteHandler.PreviewCreate)          // Preview create - no auth needed (just generates YAML)
						routes.POST("/check-conflicts", deps.RouteHandler.CheckConflicts) // Check matcher conflicts - no permission needed
						routes.GET("/:routeId", deps.RouteHandler.Get)
						routes.PUT("/:routeId", deps.RouteHandler.Update)    // Permission check in handler
						routes.DELETE("/:routeId", deps.RouteHandler.Delete) // Permission check in handler
						routes.GET("/:routeId/yaml", deps.RouteHandler.GetYAML)
						routes.GET("/:routeId/yamls", deps.RouteHandler.GetYAMLs)                // Get both HTTPRoute and SecurityPolicy YAML
						routes.POST("/:routeId/preview", deps.RouteHandler.PreviewUpdate)        // Preview update
						routes.GET("/:routeId/preview-delete", deps.RouteHandler.PreviewDelete)  // Preview delete
						routes.POST("/:routeId/deploy", deps.RouteHandler.Deploy)                // Deploy to K8s - permission check in handler
						routes.GET("/:routeId/effective-ips", deps.RouteHandler.GetEffectiveIPs) // Get effective IP allowlist from active client attachments

						// Route version history
						routes.GET("/:routeId/versions", deps.RouteVersionHandler.List)
						routes.GET("/:routeId/versions/:version", deps.RouteVersionHandler.Get)
						routes.POST("/:routeId/versions/:version/rollback", deps.RouteVersionHandler.Rollback)

						// Route-side client attachment endpoints
						routes.GET("/:routeId/clients", deps.ClientAttachmentHandler.ListRouteClients)
						routes.POST("/:routeId/clients/attach", deps.ClientAttachmentHandler.AttachFromRoute)
						routes.POST("/:routeId/clients/:attachmentId/detach", deps.ClientAttachmentHandler.RequestDetachFromRoute)
					}
				}

				// Approvals (list: Owner/Admin/Approver, approve/reject: Owner/Admin/Approver)
				approvals := projects.Group("/:projectId/approvals")
				approvals.Use(deps.PermChecker.RequireApprovalAccess(), deps.ApprovalScope)
				{
					approvals.GET("", deps.ApprovalHandler.List)
					approvals.GET("/:approvalId", deps.ApprovalHandler.Get)
					approvals.GET("/:approvalId/diff", deps.ApprovalHandler.GetDiff)
					approvals.POST("/:approvalId/stages/:stageId/approve", deps.ApprovalHandler.Approve)
					approvals.POST("/:approvalId/stages/:stageId/reject", deps.ApprovalHandler.Reject)
					approvals.POST("/:approvalId/cancel", deps.ApprovalHandler.Cancel)
					// Approval comments
					approvals.GET("/:approvalId/comments", deps.CommentHandler.List)
					approvals.POST("/:approvalId/comments", deps.CommentHandler.Create)
					// AI review trigger
					approvals.POST("/:approvalId/ai-review", deps.AIHandler.ReviewApproval)
				}

				// Client Attachment Approvals (any project member can view; approve/reject permission checked in service layer)
				clientApprovals := projects.Group("/:projectId/client-approvals")
				clientApprovals.Use(deps.PermChecker.RequireProjectAccess(), deps.ApprovalScope)
				{
					clientApprovals.GET("", deps.ClientAttachmentHandler.ListClientApprovals)
					clientApprovals.GET("/:approvalId", deps.ClientAttachmentHandler.GetClientApproval)
					clientApprovals.POST("/:approvalId/stages/:stageId/approve", deps.ClientAttachmentHandler.ApproveStage)
					clientApprovals.POST("/:approvalId/stages/:stageId/reject", deps.ClientAttachmentHandler.RejectClientApproval)
				}

				// Approval Policies (admin only)
				approvalPolicies := projects.Group("/:projectId/approval-policies")
				approvalPolicies.Use(deps.PermChecker.RequireAdminAccess())
				{
					approvalPolicies.GET("", deps.ApprovalPolicyHandler.List)
					approvalPolicies.GET("/:policyId", deps.ApprovalPolicyHandler.Get)
					approvalPolicies.POST("", deps.ApprovalPolicyHandler.Create)
					approvalPolicies.PUT("/:policyId", deps.ApprovalPolicyHandler.Update)
					approvalPolicies.DELETE("/:policyId", deps.ApprovalPolicyHandler.Delete)
				}

				// Kubernetes discovery (any project member)
				k8s := projects.Group("/:projectId/kubernetes")
				k8s.Use(deps.PermChecker.RequireProjectAccess())
				{
					k8s.GET("/namespaces", deps.K8sHandler.ListNamespaces)
					k8s.GET("/namespaces/:namespace/services", deps.K8sHandler.ListServices)
					k8s.GET("/gateway-classes", deps.K8sHandler.ListGatewayClasses)
				}

				// Project-scoped managed certificates. Nil-guarded like
				// CertificateIssuerHandler above: the handler only exists when the
				// API server has a control-plane client (i.e. running in-cluster).
				if deps.ManagedCertificateHandler != nil {
					certs := projects.Group("/:projectId/certificates")
					certs.Use(deps.PermChecker.RequireProjectAccess())
					{
						certs.GET("", deps.ManagedCertificateHandler.List)
						certs.GET("/issuers", deps.ManagedCertificateHandler.IssuersForProject)
						certs.POST("", deps.ManagedCertificateHandler.Create)
						certs.GET("/:certificateId", deps.ManagedCertificateHandler.Get)
						certs.DELETE("/:certificateId", deps.ManagedCertificateHandler.Delete)
						certs.GET("/:certificateId/status", deps.ManagedCertificateHandler.Status)
						certs.GET("/:certificateId/distribution", deps.ManagedCertificateHandler.Distribution)
						certs.POST("/:certificateId/resync", deps.ManagedCertificateHandler.Resync)
						certs.POST("/:certificateId/export", deps.ManagedCertificateHandler.RequestExport)
						certs.GET("/:certificateId/export/download", deps.ManagedCertificateHandler.ExportDownload)
					}
				}

				// Project-scoped route listing across all domains; supports backend service+namespace filter.
				projects.GET("/:projectId/routes", deps.PermChecker.RequireProjectAccess(), deps.RouteHandler.ListByProject)

				// Project-scoped single-route metrics (domain is derived from the route internally).
				projects.GET("/:projectId/routes/:routeId/metrics", deps.PermChecker.RequireProjectAccess(), deps.MetricsHandler.GetRouteMetrics)
				projects.GET("/:projectId/routes/:routeId/logs", deps.PermChecker.RequireProjectAccess(), deps.LogsHandler.GetRouteLogs)

				// Project-scoped topology aggregator (read-only).
				projects.GET("/:projectId/topology", deps.PermChecker.RequireProjectAccess(), deps.TopologyHandler.GetProjectTopology)

				// Audit logs
				projects.GET("/:projectId/audit", deps.PermChecker.RequireAuditAccess(), deps.AuditHandler.List)
				projects.GET("/:projectId/audit/export", deps.PermChecker.RequireAuditAccess(), deps.AuditHandler.Export)
				projects.DELETE("/:projectId/audit/cleanup", deps.PermChecker.RequireAdminAccess(), deps.AuditHandler.Cleanup)
			}
		}
	}

	return router
}

// lazyProjectCredentials resolves the credential source on first use, which
// lets main() build *cluster.Client and *services.ProjectService in either
// order. It exists because the two genuinely need each other: the cluster
// client reads project connection details, and ProjectService validates a
// cluster's prerequisites. cluster.Client calls these three methods lazily,
// per request (internal/cluster/client.go), never at construction, so the
// pointer is always assigned by the time any of them runs.
//
// Phase 2E Task 7 introduced this to replace
// projectService.SetKubernetesService, the last of the three
// SetKubernetesService setters.
type lazyProjectCredentials struct {
	get func() cluster.ProjectCredentials
}

func (l lazyProjectCredentials) GetByID(id uuid.UUID) (*models.Project, error) {
	return l.get().GetByID(id)
}

func (l lazyProjectCredentials) GetDecryptedToken(id uuid.UUID) (string, error) {
	return l.get().GetDecryptedToken(id)
}

func (l lazyProjectCredentials) GetDecryptedClientKey(id uuid.UUID) (string, error) {
	return l.get().GetDecryptedClientKey(id)
}
