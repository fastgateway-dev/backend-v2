package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/templateplan"
	"github.com/google/uuid"
)

// maxTemplateModules is how many files Envoy Gateway lets one EnvoyProxy list.
const maxTemplateModules = 16

// ErrTooManyModules is returned for a file that would be one too many.
var ErrTooManyModules = errors.New("this gateway template already uses 16 different modules, the most Envoy Gateway allows")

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
}

// DynamicModulesDeps are the dependencies of DynamicModules. All are required.
type DynamicModulesDeps struct {
	Repo         repository.DynamicModuleRepositoryInterface
	TemplateRepo repository.DomainTemplateRepositoryInterface
	K8sGateways  GatewayClassApplier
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
	if len(missing) > 0 {
		panic("services.NewDynamicModules: missing required dependency: " + strings.Join(missing, ", "))
	}
	return &DynamicModules{repo: deps.Repo, templates: deps.TemplateRepo, k8sGateways: deps.K8sGateways}
}

// WithTemplateLock implements TemplateModules.
func (s *DynamicModules) WithTemplateLock(ctx context.Context, templateID uuid.UUID, fn func() error) error {
	return s.repo.WithTemplateLock(ctx, templateID, fn)
}

// Registered implements TemplateModules.
func (s *DynamicModules) Registered(templateID uuid.UUID) ([]models.RegisteredModule, error) {
	return s.repo.ListRegistered(templateID)
}

// Deploy runs apply, which deploys or removes the owner's policies, with the
// owner's module registered. A nil module means the owner has none (any more).
// apply is told whether an admin stopped the module. If apply fails, every file
// the owner had stays registered, because a live policy may still use it.
//
// An owner that has no module and never had one skips the lock.
func (s *DynamicModules) Deploy(ctx context.Context, templateID uuid.UUID, owner models.ModuleOwner, module *models.DynamicModuleExtensionConfig, apply func(stopped bool) error) error {
	if module == nil {
		had, err := s.repo.HasUses(templateID, owner)
		if err != nil {
			return fmt.Errorf("read dynamic modules: %w", err)
		}
		if !had {
			return apply(false)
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
			return err
		}
		released, err := s.repo.DeleteUses(templateID, owner, name)
		if err != nil {
			return fmt.Errorf("release dynamic modules: %w", err)
		}
		if released > 0 {
			// Not an error for the caller: the deploy is done, and an unused
			// entry is removed by the next write.
			if err := s.writeTemplate(ctx, templateID, nil); err != nil {
				log.Printf("Remove unused dynamic modules from gateway template %s: %v", templateID, err)
			}
		}
		return nil
	})
}

// register adds the module to the template's list and records the use. A
// stopped module is only recorded.
func (s *DynamicModules) register(ctx context.Context, templateID uuid.UUID, owner models.ModuleOwner, module *models.DynamicModuleExtensionConfig) (stopped bool, err error) {
	if stopped, err = s.repo.IsStopped(templateID, module.SHA256); err != nil {
		return false, fmt.Errorf("read stopped dynamic modules: %w", err)
	}
	file := models.RegisteredModule{Name: module.RegisteredName(), URL: module.URL, SHA256: module.SHA256}
	if !stopped {
		// The cluster first: a file it refuses must not be recorded, or every
		// later change to the template would be refused too.
		if err := s.writeTemplate(ctx, templateID, &file); err != nil {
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
// plus added, if any. The caller holds the template's lock.
func (s *DynamicModules) writeTemplate(ctx context.Context, templateID uuid.UUID, added *models.RegisteredModule) error {
	modules, err := s.repo.ListRegistered(templateID)
	if err != nil {
		return fmt.Errorf("read dynamic modules: %w", err)
	}
	if added != nil {
		if modules, err = withModule(modules, *added); err != nil {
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
