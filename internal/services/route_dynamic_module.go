package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// checkRouteDynamicModule validates the dynamic module of a route that is being
// saved or previewed. routeID is nil for a new route. It downloads the file, so
// it belongs after every cheaper check.
func checkRouteDynamicModule(modules ModuleManager, policies repository.EnvoyExtensionPolicyRepositoryInterface, domain *models.Domain, routeID *uuid.UUID, input *routeplan.EnvoyExtensionPolicyInput) (*modulecheck.Result, error) {
	if input == nil || input.DynamicModule == nil {
		return nil, nil
	}
	var previous *models.DynamicModuleExtensionConfig
	if routeID != nil {
		policy, err := policies.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("load envoy extension policy for route %s: %w", *routeID, err)
		}
		if err == nil {
			previous = dynamicModuleOf(policy)
		}
	}
	return modules.Validate(context.Background(), domain.ProjectID, domain.DomainTemplateID, input.DynamicModule, previous)
}

// moduleWarnings returns what a save has to say about the check of its module.
func moduleWarnings(check *modulecheck.Result) []string {
	if check == nil || check.Warning == "" {
		return nil
	}
	return []string{"Dynamic module: " + check.Warning}
}

// dynamicModuleOf returns the policy's dynamic module, or nil.
func dynamicModuleOf(policy *models.EnvoyExtensionPolicy) *models.DynamicModuleExtensionConfig {
	if policy == nil {
		return nil
	}
	return policy.Config.DynamicModule
}
