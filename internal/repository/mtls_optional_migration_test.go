package repository_test

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// client_traffic_policies.domain_id is UNIQUE, so each row gets its own seeded
// domain (seedProject's cleanup removes it, cascading to the settings row).
func TestMigration000053_ClearsOptionalWithMatchers(t *testing.T) {
	db := requirePostgres(t)

	seed := func(config string) uuid.UUID {
		projectID, domainID, _, _ := seedProject(t, db)
		require.NoError(t, db.Exec(`
			INSERT INTO client_traffic_policies (domain_id, project_id, config, created_at, updated_at)
			VALUES (?, ?, ?::jsonb, NOW(), NOW())`,
			domainID, projectID, config).Error)
		return domainID
	}

	withSAN := seed(`{"mtls":{"enabled":true,"optional":true,"sanWhitelist":[{"type":"DNS","value":"a.example"}]}}`)
	withHash := seed(`{"mtls":{"enabled":true,"optional":true,"hashWhitelist":["abababababababababababababababababababababababababababababababab"]}}`)
	noMatchers := seed(`{"mtls":{"enabled":true,"optional":true}}`)

	up, err := os.ReadFile("../../migrations/000053_mtls_optional_with_matchers.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(up)).Error)

	optional := func(domainID uuid.UUID) string {
		var value string
		require.NoError(t, db.Raw(
			`SELECT config->'mtls'->>'optional' FROM client_traffic_policies WHERE domain_id = ?`,
			domainID).Scan(&value).Error)
		return value
	}

	assert.Equal(t, "false", optional(withSAN))
	assert.Equal(t, "false", optional(withHash))
	assert.Equal(t, "true", optional(noMatchers))
}
