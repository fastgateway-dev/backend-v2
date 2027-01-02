package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
)

var (
	ErrModuleNotFound = errors.New("no such dynamic module on this gateway template")
	// ErrGatewayNotUpdated means the cluster didn't take the template's new
	// list of files. Trying again finishes the change.
	ErrGatewayNotUpdated = errors.New("the cluster did not accept the gateway template's new list of dynamic modules; try again")
)

// PoliciesFailedError means some live policies could not be changed. Trying
// again finishes the change.
type PoliciesFailedError struct {
	Policies []string // as namespace/name; empty if they couldn't even be listed
	Err      error
}

func (e *PoliciesFailedError) Error() string {
	return fmt.Sprintf("some policies could not be changed, try again: %v", e.Err)
}

func (e *PoliciesFailedError) Unwrap() error { return e.Err }

// TemplateModule is a file the gateways of a template have, or had until an
// admin stopped it.
type TemplateModule struct {
	URL       string       `json:"url,omitempty"` // empty for a stopped file that nothing uses any more
	SHA256    string       `json:"sha256"`
	Stopped   bool         `json:"stopped"`
	StoppedBy string       `json:"stoppedBy,omitempty"`
	StoppedAt *time.Time   `json:"stoppedAt,omitempty"`
	Routes    []ModuleUser `json:"routes"`
	Domains   []ModuleUser `json:"domains"`
}

// ModuleUser is a route or a domain that has a module deployed.
type ModuleUser struct {
	ID       uuid.UUID `json:"id"`
	DomainID uuid.UUID `json:"domainId"`
	Name     string    `json:"name"`
}

// List returns the template's modules with who uses them.
func (s *DynamicModules) List(templateID uuid.UUID) ([]TemplateModule, error) {
	users, err := s.repo.ListUsers(templateID)
	if err != nil {
		return nil, fmt.Errorf("read dynamic modules: %w", err)
	}
	stopped, err := s.repo.ListStopped(templateID)
	if err != nil {
		return nil, fmt.Errorf("read stopped dynamic modules: %w", err)
	}
	modules := []TemplateModule{}
	for _, u := range users {
		i := slices.IndexFunc(modules, func(m TemplateModule) bool { return m.URL == u.URL && m.SHA256 == u.SHA256 })
		if i < 0 {
			i = len(modules)
			modules = append(modules, TemplateModule{URL: u.URL, SHA256: u.SHA256, Routes: []ModuleUser{}, Domains: []ModuleUser{}})
		}
		switch {
		case u.DomainID == nil: // deleted
		case u.RouteID != nil:
			modules[i].Routes = append(modules[i].Routes, ModuleUser{ID: *u.RouteID, DomainID: *u.DomainID, Name: u.OwnerName})
		default:
			modules[i].Domains = append(modules[i].Domains, ModuleUser{ID: *u.DomainID, DomainID: *u.DomainID, Name: u.OwnerName})
		}
	}
	for _, st := range stopped {
		used := false
		for i := range modules {
			if modules[i].SHA256 == st.SHA256 {
				used = true
				modules[i].Stopped, modules[i].StoppedBy, modules[i].StoppedAt = true, st.StoppedByName, &st.StoppedAt
			}
		}
		if !used {
			modules = append(modules, TemplateModule{SHA256: st.SHA256, Stopped: true, StoppedBy: st.StoppedByName, StoppedAt: &st.StoppedAt, Routes: []ModuleUser{}, Domains: []ModuleUser{}})
		}
	}
	return modules, nil
}

// Stop takes a file out of every gateway of the template at once, and keeps
// every later deploy from bringing it back. It returns the URLs the file was
// loaded from. After an error it can be called again.
func (s *DynamicModules) Stop(ctx context.Context, templateID uuid.UUID, sha256 string, by uuid.UUID) (urls []string, err error) {
	err = s.repo.WithTemplateLock(ctx, templateID, func() error {
		users, stopped, err := s.usersOf(templateID, sha256)
		if err != nil {
			return err
		}
		if len(users) == 0 && !stopped {
			return ErrModuleNotFound
		}
		urls = urlsOf(users)
		if err := s.repo.Stop(&models.StoppedDynamicModule{DomainTemplateID: templateID, SHA256: sha256, StoppedBy: &by, StoppedAt: time.Now()}); err != nil {
			return fmt.Errorf("store the stop: %w", err)
		}
		// The policies first: Envoy Gateway rejects a policy whose module isn't
		// registered, and the route then answers with errors.
		if err := s.setLivePolicies(ctx, templateID, users, true); err != nil {
			return err
		}
		if err := s.repo.SetRegistered(templateID, sha256, false); err != nil {
			return fmt.Errorf("release the dynamic module: %w", err)
		}
		if err := s.writeTemplate(ctx, templateID); err != nil {
			return fmt.Errorf("%w: %w", ErrGatewayNotUpdated, err)
		}
		return nil
	})
	return urls, err
}

// Allow undoes Stop. The stop is forgotten last, so after an error the module
// still shows as stopped and Allow can be called again.
func (s *DynamicModules) Allow(ctx context.Context, templateID uuid.UUID, sha256 string) (urls []string, err error) {
	err = s.repo.WithTemplateLock(ctx, templateID, func() error {
		users, stopped, err := s.usersOf(templateID, sha256)
		if err != nil {
			return err
		}
		if !stopped {
			return ErrModuleNotFound
		}
		urls = urlsOf(users)
		if len(users) > 0 {
			var files []models.RegisteredModule
			for _, u := range users {
				if f := (models.RegisteredModule{Name: u.Name, URL: u.URL, SHA256: u.SHA256}); !slices.Contains(files, f) {
					files = append(files, f)
				}
			}
			if err := s.writeTemplate(ctx, templateID, files...); err != nil {
				if errors.Is(err, ErrTooManyModules) {
					return err
				}
				return fmt.Errorf("%w: %w", ErrGatewayNotUpdated, err)
			}
			if err := s.repo.SetRegistered(templateID, sha256, true); err != nil {
				return fmt.Errorf("register the dynamic module: %w", err)
			}
			if err := s.setLivePolicies(ctx, templateID, users, false); err != nil {
				return err
			}
		}
		if err := s.repo.Allow(templateID, sha256); err != nil {
			return fmt.Errorf("remove the stop: %w", err)
		}
		return nil
	})
	return urls, err
}

// usersOf returns who uses the file, under any URL, and whether it is stopped.
func (s *DynamicModules) usersOf(templateID uuid.UUID, sha256 string) (users []models.DynamicModuleUser, stopped bool, err error) {
	if users, err = s.repo.ListUsers(templateID); err != nil {
		return nil, false, fmt.Errorf("read dynamic modules: %w", err)
	}
	users = slices.DeleteFunc(users, func(u models.DynamicModuleUser) bool { return u.SHA256 != sha256 })
	if stopped, err = s.repo.IsStopped(templateID, sha256); err != nil {
		return nil, false, fmt.Errorf("read stopped dynamic modules: %w", err)
	}
	return users, stopped, nil
}

func urlsOf(users []models.DynamicModuleUser) []string {
	var urls []string
	for _, u := range users {
		if !slices.Contains(urls, u.URL) {
			urls = append(urls, u.URL)
		}
	}
	return urls
}

// setLivePolicies changes the live policies of every gateway that has the
// file. It goes on after a failure, and then returns a PoliciesFailedError.
func (s *DynamicModules) setLivePolicies(ctx context.Context, templateID uuid.UUID, users []models.DynamicModuleUser, stopped bool) error {
	template, err := s.templates.GetByID(templateID)
	if err != nil {
		return fmt.Errorf("read gateway template: %w", err)
	}
	var failed []string
	var errs []error
	done := map[string]bool{}
	for _, u := range users {
		if u.DomainID == nil {
			continue // deleted: it has no live policy
		}
		gatewayID := u.DomainID.String()
		if key := strings.Join([]string{gatewayID, u.Name}, "/"); !done[key] {
			done[key] = true
			names, err := s.k8sPolicies.SetDynamicModuleStopped(ctx, template.ProjectID, u.Namespace, gatewayID, u.Name, stopped)
			if err != nil {
				failed, errs = append(failed, names...), append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return &PoliciesFailedError{Policies: failed, Err: errors.Join(errs...)}
	}
	return nil
}
