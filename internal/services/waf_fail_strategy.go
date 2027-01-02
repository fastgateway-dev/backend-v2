package services

import (
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/routeplan"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// fillWafFailStrategy rejects an unknown wafPolicy.failStrategy and fills in one
// that was left out: a new WAF fails open, and a route that already has a WAF
// keeps its strategy, so a client that doesn't know the field can't weaken it.
// routeID is nil on create.
func fillWafFailStrategy(repo repository.WafPolicyRepositoryInterface, routeID *uuid.UUID, waf *routeplan.WafPolicyInput) error {
	if waf == nil {
		return nil
	}
	if err := models.ValidateWafFailStrategy(waf.FailStrategy); err != nil {
		return fmt.Errorf("wafPolicy.%w", err)
	}
	if waf.FailStrategy != "" {
		return nil
	}
	if routeID != nil {
		stored, err := repo.GetByRouteID(*routeID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && stored != nil {
			waf.FailStrategy = stored.Config.FailStrategy
			return nil
		}
	}
	waf.FailStrategy = models.WafFailOpen
	return nil
}
