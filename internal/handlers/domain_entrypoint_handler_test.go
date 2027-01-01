package handlers_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/handlers"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// domainEntrypointRouter mounts the endpoint the way cmd/server/main.go does.
func domainEntrypointRouter() (*gin.Engine, *mocks.MockDomainEntrypointService) {
	svc := new(mocks.MockDomainEntrypointService)
	h := handlers.NewDomainEntrypointHandler(svc)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("user", testUser()); c.Next() })
	r.GET("/projects/:projectId/domains/:domainId/entrypoint", h.Get)
	return r, svc
}

// getDomainEntrypoint calls the endpoint with a service that returns ep, err.
func getDomainEntrypoint(t *testing.T, ep *services.DomainEntrypoint, err error) (int, string) {
	t.Helper()
	r, svc := domainEntrypointRouter()
	projectID, domainID := uuid.New(), uuid.New()
	svc.On("Entrypoint", mock.Anything, projectID, domainID).Return(ep, err)

	w := doStream(r, "GET", fmt.Sprintf("/projects/%s/domains/%s/entrypoint", projectID, domainID), nil)

	svc.AssertExpectations(t)
	return w.Code, w.Body.String()
}

func TestDomainEntrypointHandler_Get_Success(t *testing.T) {
	code, body := getDomainEntrypoint(t, &services.DomainEntrypoint{
		Hostname:  "api.example.com",
		Ready:     true,
		Addresses: []services.DomainEntrypointAddress{{Value: "203.0.113.10", Type: "ip", RecordType: "A"}},
		Mode:      services.EntrypointModeDedicated,
		Status:    models.DomainStatusActive,
	}, nil)

	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{
		"hostname": "api.example.com",
		"ready": true,
		"addresses": [{"value": "203.0.113.10", "type": "ip", "recordType": "A"}],
		"mode": "dedicated",
		"status": "active",
		"statusMessage": ""
	}`, body)
}

func TestDomainEntrypointHandler_Get_NotReady(t *testing.T) {
	code, body := getDomainEntrypoint(t, &services.DomainEntrypoint{
		Hostname:  "api.example.com",
		Addresses: []services.DomainEntrypointAddress{},
		Mode:      services.EntrypointModeShared,
		Status:    models.DomainStatusPending,
	}, nil)

	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body, `"ready":false`)
	assert.Contains(t, body, `"addresses":[]`)
}

func TestDomainEntrypointHandler_Get_ErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		code    int
		message string
	}{
		{"not found", services.ErrDomainNotFound, http.StatusNotFound, "Domain not found"},
		{"cluster read failed", fmt.Errorf("%w: dial tcp 10.0.0.1:6443", services.ErrGatewayReadFailed), http.StatusBadGateway, "Failed to read the domain's Gateway from the cluster"},
		{"other error", errors.New("db down"), http.StatusInternalServerError, "Failed to get the domain entry point"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := getDomainEntrypoint(t, nil, tc.err)

			assert.Equal(t, tc.code, code)
			assert.JSONEq(t, fmt.Sprintf(`{"error": %q}`, tc.message), body)
		})
	}
}

func TestDomainEntrypointHandler_Get_InvalidIDs(t *testing.T) {
	for name, path := range map[string]string{
		"project": "/projects/not-a-uuid/domains/" + uuid.NewString() + "/entrypoint",
		"domain":  "/projects/" + uuid.NewString() + "/domains/not-a-uuid/entrypoint",
	} {
		t.Run(name, func(t *testing.T) {
			r, svc := domainEntrypointRouter()

			w := doStream(r, "GET", path, nil)

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			svc.AssertNotCalled(t, "Entrypoint", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}
