package services

import (
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// domainBufferSettings returns the domain's traffic policy for
// routeplan.BuildRouteTrafficPolicyConfig. It is only looked up when waf reads
// request bodies, because nothing else uses it.
func domainBufferSettings(repo repository.BackendTrafficPolicyRepositoryInterface, domainID uuid.UUID, waf *models.WafPolicyConfig) (*models.BackendTrafficPolicyConfig, error) {
	if !waf.InspectsRequestBody() {
		return nil, nil
	}
	policy, err := repo.GetByDomainID(domainID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load backend traffic policy of domain %s: %w", domainID, err)
	}
	if policy == nil {
		return nil, nil
	}
	return &policy.Config, nil
}

// wafConfigOf returns the config of a stored WAF policy, or nil without one.
func wafConfigOf(policy *models.WafPolicy) *models.WafPolicyConfig {
	if policy == nil {
		return nil
	}
	return &policy.Config
}
