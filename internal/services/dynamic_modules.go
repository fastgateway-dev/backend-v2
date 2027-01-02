package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/templateplan"
	"github.com/google/uuid"
)

// maxTemplateModules is how many files Envoy Gateway lets one EnvoyProxy list.
const maxTemplateModules = 16

var (
	// ErrInvalidDynamicModule marks a module that can't be saved. It is always
	// joined with the reason.
	ErrInvalidDynamicModule = errors.New("dynamicModule")

	ErrNeedsEnvoyGateway18 = errors.New("requires Envoy Gateway 1.8 or later")
	ErrTooManyModules      = errors.New("this gateway template already uses 16 different modules, the most Envoy Gateway allows")
	ErrModuleStopped       = errors.New("an admin stopped this module on this gateway template")
	ErrModuleNeedsTemplate = errors.New("the domain has no gateway template to load the module")

	// ErrModuleStillUsed is what a Deploy's apply returns when it worked, but
	// left a live policy that may still use the old module.
	ErrModuleStillUsed = errors.New("the old dynamic module is still in use")
)

// ModuleManager is what routes and domains need from DynamicModules. The
// template ID is the domain's, which can be nil.
type ModuleManager interface {
	Validate(ctx context.Context, projectID uuid.UUID, templateID *uuid.UUID, module, previous *models.DynamicModuleExtensionConfig) (*modulecheck.Result, error)
	Deploy(ctx context.Context, templateID *uuid.UUID, owner models.ModuleOwner, module *models.DynamicModuleExtensionConfig, apply func(stopped bool) error) error
	Stopped(templateID *uuid.UUID, module *models.DynamicModuleExtensionConfig) bool
	RoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error)
}

// ModuleChecker looks at a file before it is saved. *modulecheck.Checker
// implements it.
type ModuleChecker interface {
	Check(ctx context.Context, url, sha256 string) (modulecheck.Result, error)
}

// TemplateModules is what the gateway template service needs from
// DynamicModules: saving a template must not remove its modules.
type TemplateModules interface {
	// WithTemplateLock runs fn while nothing else changes the template.
	WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error
	// Registered returns the files the template's gateways may load.
	Registered(templateID uuid.UUID) ([]models.RegisteredModule, error)
}

// DynamicModules keeps each gateway template's list of Envoy dynamic modules
// in step with the routes and domains that use them. Envoy Gateway rejects a
// policy whose module isn't on that list, so a file is added before the policy
// that uses it, and removed after.
type DynamicModules struct {
	repo        repository.DynamicModuleRepositoryInterface
	templates   repository.DomainTemplateRepositoryInterface
	k8sGateways GatewayClassApplier
	k8sPolicies DynamicModuleStopper

	capabilities l4VersionResolver
	checker      ModuleChecker
}

// DynamicModulesDeps are the dependencies of DynamicModules. All are required.
type DynamicModulesDeps struct {
	Repo         repository.DynamicModuleRepositoryInterface
	TemplateRepo repository.DomainTemplateRepositoryInterface
	K8sGateways  GatewayClassApplier
	K8sPolicies  DynamicModuleStopper
	Capabilities l4VersionResolver
	Checker      ModuleChecker
}

// NewDynamicModules creates a DynamicModules.
func NewDynamicModules(deps DynamicModulesDeps) *DynamicModules {
	var missing []string
	if deps.Repo == nil {
		missing = append(missing, "Repo")
	}
	if deps.TemplateRepo == nil {
		missing = append(missing, "TemplateRepo")
	}
	if deps.K8sGateways == nil {
		missing = append(missing, "K8sGateways")
	}
	if deps.K8sPolicies == nil {
		missing = append(missing, "K8sPolicies")
	}
	if deps.Capabilities == nil {
		missing = append(missing, "Capabilities")
	}
	if deps.Checker == nil {
		missing = append(missing, "Checker")
	}
	if len(missing) > 0 {
		panic("services.NewDynamicModules: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &DynamicModules{repo: deps.Repo, templates: deps.TemplateRepo, k8sGateways: deps.K8sGateways, k8sPolicies: deps.K8sPolicies, capabilities: deps.Capabilities, checker: deps.Checker}
}

// WithTemplateLock implements TemplateModules.
func (s *DynamicModules) WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error {
	return s.repo.WithTemplateLock(ctx, templateID, fn)
}

// Registered implements TemplateModules.
func (s *DynamicModules) Registered(templateID uuid.UUID) ([]models.RegisteredModule, error) {
	return s.repo.ListRegistered(templateID)
}

// Validate checks a module before it is saved, and lowercases its checksum.
// previous is the stored module; an unchanged file isn't downloaded again, and
// then the result is nil.
func (s *DynamicModules) Validate(ctx context.Context, projectID uuid.UUID, templateID *uuid.UUID, module, previous *models.DynamicModuleExtensionConfig) (*modulecheck.Result, error) {
	if module == nil {
		return nil, nil
	}
	invalid := func(err error) error { return fmt.Errorf("%w: %w", ErrInvalidDynamicModule, err) }
	if err := module.Validate(); err != nil {
		return nil, invalid(err)
	}
	if templateID == nil {
		return nil, invalid(ErrModuleNeedsTemplate)
	}
	if !reflect.DeepEqual(module, previous) && !s.capabilities.Has(ctx, projectID, capabilities.CapDynamicModules) {
		return nil, invalid(ErrNeedsEnvoyGateway18)
	}
	stopped, err := s.repo.IsStopped(*templateID, module.SHA256)
	if err != nil {
		return nil, fmt.Errorf("read stopped dynamic modules: %w", err)
	}
	if stopped {
		return nil, invalid(ErrModuleStopped)
	}
	registered, err := s.repo.ListRegistered(*templateID)
	if err != nil {
		return nil, fmt.Errorf("read dynamic modules: %w", err)
	}
	if _, err := withModule(registered, registeredModule(module)); err != nil {
		return nil, invalid(err)
	}
	if previous != nil && module.URL == previous.URL && module.SHA256 == previous.SHA256 {
		return nil, nil
	}
	result, err := s.checker.Check(ctx, module.URL, module.SHA256)
	if err != nil {
		return nil, invalid(err)
	}
	return &result, nil
}

// Stopped reports whether an admin stopped the module. It is for showing only:
// when that can't be read, the answer is no.
func (s *DynamicModules) Stopped(templateID *uuid.UUID, module *models.DynamicModuleExtensionConfig) bool {
	if templateID == nil || module == nil {
		return false
	}
	stopped, err := s.repo.IsStopped(*templateID, module.SHA256)
	if err != nil {
		log.Printf("Read stopped dynamic modules of gateway template %s: %v", *templateID, err)
	}
	return stopped
}

// RoutesWithOwnExtensions returns the domain's routes that have an extension
// or a WAF of their own. Envoy Gateway doesn't run the domain's extensions on
// those.
func (s *DynamicModules) RoutesWithOwnExtensions(domainID uuid.UUID) ([]models.RouteRef, error) {
	return s.repo.ListRoutesWithOwnExtensions(domainID)
}

// Deploy runs apply, which deploys or removes the owner's policies, with the
// owner's module registered. A nil module means the owner has none (any more).
// apply is told whether an admin stopped the module. If apply fails, every file
// the owner had stays registered, because a live policy may still use it.
//
// An owner that has no module and never had one skips the lock.
func (s *DynamicModules) Deploy(ctx context.Context, domainTemplateID *uuid.UUID, owner models.ModuleOwner, module *models.DynamicModuleExtensionConfig, apply func(stopped bool) error) error {
	// Cleanup problems that only concern the module don't fail the deploy.
	settle := func(err error) error {
		if errors.Is(err, ErrModuleStillUsed) {
			log.Printf("Dynamic modules stay registered: %v", err)
			return nil
		}
		return err
	}
	if domainTemplateID == nil {
		if module != nil {
			return ErrModuleNeedsTemplate
		}
		return settle(apply(false))
	}
	templateID := *domainTemplateID
	if module == nil {
		had, err := s.repo.HasUses(templateID, owner)
		if err != nil {
			return fmt.Errorf("read dynamic modules: %w", err)
		}
		if !had {
			return settle(apply(false))
		}
	}
	return s.repo.WithTemplateLock(ctx, templateID, func() error {
		var stopped bool
		var name string
		if module != nil {
			var err error
			if stopped, err = s.register(ctx, templateID, owner, module); err != nil {
				return err
			}
			name = module.RegisteredName()
		}
		if err := apply(stopped); err != nil {
			return settle(err)
		}
		// Not an error for the caller: the deploy is done, and what is left is
		// removed by the owner's next deploy or the template's next write.
		if err := s.release(ctx, templateID, owner, name, stopped); err != nil {
			log.Printf("Remove unused dynamic modules from gateway template %s: %v", templateID, err)
		}
		return nil
	})
}

// release takes what the owner's policies no longer name off the template's
// list: every file but the one named name, and that one too if it is stopped.
func (s *DynamicModules) release(ctx context.Context, templateID uuid.UUID, owner models.ModuleOwner, name string, stopped bool) error {
	released, err := s.repo.DeleteUses(templateID, owner, name)
	if err != nil {
		return err
	}
	if stopped {
		n, err := s.repo.Unregister(templateID, owner, name)
		if err != nil {
			return err
		}
		released += n
	}
	if released == 0 {
		return nil
	}
	return s.writeTemplate(ctx, templateID)
}

// register adds the module to the template's list and records the use. A
// stopped module is only recorded. If it is still on the list, because Stop
// could not change the owner's policies, it stays there until they are applied.
func (s *DynamicModules) register(ctx context.Context, templateID uuid.UUID, owner models.ModuleOwner, module *models.DynamicModuleExtensionConfig) (stopped bool, err error) {
	if stopped, err = s.repo.IsStopped(templateID, module.SHA256); err != nil {
		return false, fmt.Errorf("read stopped dynamic modules: %w", err)
	}
	file := registeredModule(module)
	if !stopped {
		// The cluster first: a file it refuses must not be recorded, or every
		// later change to the template would be refused too.
		if err := s.writeTemplate(ctx, templateID, file); err != nil {
			return false, err
		}
	}
	if err := s.repo.AddUse(&models.DynamicModuleUse{
		DomainTemplateID: templateID, RouteID: owner.RouteID, DomainID: owner.DomainID,
		Name: file.Name, URL: file.URL, SHA256: file.SHA256, Registered: !stopped,
	}); err != nil {
		return false, fmt.Errorf("record dynamic module: %w", err)
	}
	return stopped, nil
}

// writeTemplate updates the template's EnvoyProxy with the registered files
// plus added. The caller holds the template's lock.
func (s *DynamicModules) writeTemplate(ctx context.Context, templateID uuid.UUID, added ...models.RegisteredModule) error {
	modules, err := s.repo.ListRegistered(templateID)
	if err != nil {
		return fmt.Errorf("read dynamic modules: %w", err)
	}
	for _, m := range added {
		if modules, err = withModule(modules, m); err != nil {
			return err
		}
	}
	template, err := s.templates.GetByID(templateID)
	if err != nil {
		return fmt.Errorf("read gateway template: %w", err)
	}
	if err := s.k8sGateways.UpdateEnvoyProxy(ctx, template.ProjectID, templateplan.BuildEnvoyProxyConfig(template, modules)); err != nil {
		return fmt.Errorf("update the gateway template's dynamic modules: %w", err)
	}
	return nil
}

func registeredModule(m *models.DynamicModuleExtensionConfig) models.RegisteredModule {
	return models.RegisteredModule{Name: m.RegisteredName(), URL: m.URL, SHA256: m.SHA256}
}

// withModule returns modules with added, or ErrTooManyModules.
func withModule(modules []models.RegisteredModule, added models.RegisteredModule) ([]models.RegisteredModule, error) {
	if slices.Contains(modules, added) {
		return modules, nil
	}
	if len(modules) >= maxTemplateModules {
		return nil, ErrTooManyModules
	}
	return append(slices.Clone(modules), added), nil
}
