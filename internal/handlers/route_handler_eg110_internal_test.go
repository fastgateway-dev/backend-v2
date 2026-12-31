package handlers

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/stretchr/testify/assert"
)

func TestRouteWriteKnownErrorStatus_NeedsEG110(t *testing.T) {
	status, ok := routeWriteKnownErrorStatus(fmt.Errorf("field %w", services.ErrNeedsEnvoyGateway110))

	assert.True(t, ok)
	assert.Equal(t, http.StatusBadRequest, status)
}
