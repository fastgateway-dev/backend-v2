package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/stretchr/testify/assert"
)

func TestDynamicModuleErrorStatus(t *testing.T) {
	busy := fmt.Errorf("wrapped: %w", repository.ErrTemplateBusy)
	invalid := fmt.Errorf("%w: %w", services.ErrInvalidDynamicModule, services.ErrModuleStopped)

	assert.Equal(t, http.StatusConflict, routeDeployErrorStatus(busy))
	assert.Equal(t, http.StatusBadRequest, routeWriteErrorStatus(invalid))
	assert.Equal(t, http.StatusBadRequest, rollbackErrorStatus(invalid))
	// The checker's own words must not turn into another status.
	assert.Equal(t, http.StatusBadRequest, rollbackErrorStatus(fmt.Errorf("%w: file not found", services.ErrInvalidDynamicModule)))

	assert.Equal(t, http.StatusConflict, domainSettingsErrorStatus(busy))
	assert.Equal(t, http.StatusBadRequest, domainSettingsErrorStatus(fmt.Errorf("%w: %w", services.ErrInvalidDomainSettings, invalid)))
	assert.Equal(t, http.StatusBadGateway, domainSettingsErrorStatus(fmt.Errorf("%w: apiserver down", services.ErrClusterCleanup)))
	assert.Equal(t, http.StatusInternalServerError, domainSettingsErrorStatus(errors.New("boom")))
}
