package handlers

import (
	"errors"
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// cleanupStatus maps a delete error to 502 Bad Gateway when the delete
// stopped because its cluster (or DNS provider) cleanup failed: the entity is
// still there and the delete can be retried once the cluster answers. Any
// other error keeps the caller's fallback status.
func cleanupStatus(err error, fallback int) int {
	if errors.Is(err, services.ErrClusterCleanup) {
		return http.StatusBadGateway
	}
	return fallback
}
