package handlers

import (
	"errors"
	"log"
	"net/http"

	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// DomainEntrypointHandler serves where a domain's traffic must be pointed.
type DomainEntrypointHandler struct {
	entrypoints DomainEntrypointServiceInterface
}

// NewDomainEntrypointHandler creates a new domain entry point handler
func NewDomainEntrypointHandler(svc DomainEntrypointServiceInterface) *DomainEntrypointHandler {
	return &DomainEntrypointHandler{entrypoints: svc}
}

// Get returns the entry point of a domain: its hostname, its Gateway's
// addresses and the DNS record type of each. Project access is enforced by the
// route group; the service keeps the domain within the project.
func (h *DomainEntrypointHandler) Get(c *gin.Context) {
	projectID, err := uuid.Parse(c.Param("projectId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid project ID"})
		return
	}
	domainID, err := uuid.Parse(c.Param("domainId"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid domain ID"})
		return
	}

	entrypoint, err := h.entrypoints.Entrypoint(c.Request.Context(), projectID, domainID)
	switch {
	case err == nil:
		c.JSON(http.StatusOK, entrypoint)
	case errors.Is(err, services.ErrDomainNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "Domain not found"})
	case errors.Is(err, services.ErrGatewayReadFailed):
		// The cause names cluster internals: log it, do not return it.
		log.Printf("Failed to get the entry point of domain %s: %v", domainID, err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "Failed to read the domain's Gateway from the cluster"})
	default:
		log.Printf("Failed to get the entry point of domain %s: %v", domainID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get the domain entry point"})
	}
}
