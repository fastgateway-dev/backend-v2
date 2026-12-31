package repository_test

import (
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The counts behind the delete guards: DomainService.Delete refuses while
// CountRoutes > 0 and ProjectService.Delete while CountDeployedResources is
// not empty.

func TestDomainRepository_CountRoutes(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDomainRepository(db)
	_, domainID, teamID, userID := seedProject(t, db)

	n, err := repo.CountRoutes(domainID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	seedRoute(t, db, domainID, teamID, userID, "r1", nil, nil)
	seedRoute(t, db, domainID, teamID, userID, "r2", nil, nil)

	n, err = repo.CountRoutes(domainID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), n)

	n, err = repo.CountRoutes(uuid.New())
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)
}

func TestProjectRepository_CountDeployedResources(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewProjectRepository(db)
	projectID, _, _, userID := seedProject(t, db)

	// seedProject creates one domain.
	c, err := repo.CountDeployedResources(projectID)
	require.NoError(t, err)
	assert.Equal(t, repository.ProjectResourceCounts{Domains: 1}, c)
	assert.False(t, c.Empty())

	tmplID := insertTemplate(t, db, projectID, userID, true)
	streams := repository.NewStreamRepository(db)
	s := &models.Stream{ProjectID: projectID, Name: "count-gw", Namespace: "fastgateway-system",
		GatewayTemplateID: tmplID, K8sGatewayName: "str-count-gw", K8sGatewayClass: "public-lb"}
	require.NoError(t, streams.Create(s))
	t.Cleanup(func() { _ = streams.Delete(s.ID) })

	mcRepo := repository.NewManagedCertificateRepository(db)
	issuerID := seedIssuer(t, db, userID)
	certID := seedManagedCertificate(t, mcRepo, projectID, issuerID, userID, "count-cert", models.ManagedCertStatusReady)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM managed_certificates WHERE id = ?`, certID).Error })

	c, err = repo.CountDeployedResources(projectID)
	require.NoError(t, err)
	assert.Equal(t, repository.ProjectResourceCounts{Domains: 1, Streams: 1, ManagedCertificates: 1}, c)

	empty, err := repo.CountDeployedResources(uuid.New())
	require.NoError(t, err)
	assert.True(t, empty.Empty())
}
