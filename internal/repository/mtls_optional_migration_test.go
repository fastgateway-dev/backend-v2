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

	withSAN := seed(`{"clientConnection":{"bufferLimit":"32Ki"},"mtls":{"enabled":true,"optional":true,"caCerts":[{"id":"ca-1","name":"root","secretName":"root-ca"}],"sanWhitelist":[{"type":"DNS","value":"a.example"}]}}`)
	withHash := seed(`{"mtls":{"enabled":true,"optional":true,"sanWhitelist":null,"hashWhitelist":["abababababababababababababababababababababababababababababababab"]}}`)

	// Rows the migration must leave exactly as they are.
	untouched := map[string]string{
		"no matchers":      `{"mtls":{"enabled":true,"optional":true}}`,
		"no mtls key":      `{"clientConnection":{"bufferLimit":"32Ki"}}`,
		"empty arrays":     `{"mtls":{"enabled":true,"optional":true,"sanWhitelist":[],"hashWhitelist":[]}}`,
		"null whitelists":  `{"mtls":{"enabled":true,"optional":true,"sanWhitelist":null,"hashWhitelist":null}}`,
		"required already": `{"mtls":{"enabled":true,"optional":false,"sanWhitelist":null}}`,
	}
	untouchedIDs := map[string]uuid.UUID{}
	for name, config := range untouched {
		untouchedIDs[name] = seed(config)
	}

	up, err := os.ReadFile("../../migrations/000053_mtls_optional_with_matchers.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(up)).Error)

	stored := func(domainID uuid.UUID) string {
		var value string
		require.NoError(t, db.Raw(
			`SELECT config::text FROM client_traffic_policies WHERE domain_id = ?`,
			domainID).Scan(&value).Error)
		return value
	}

	// Only mtls.optional changes; the rest of the config survives.
	assert.JSONEq(t, `{"clientConnection":{"bufferLimit":"32Ki"},"mtls":{"enabled":true,"optional":false,"caCerts":[{"id":"ca-1","name":"root","secretName":"root-ca"}],"sanWhitelist":[{"type":"DNS","value":"a.example"}]}}`, stored(withSAN))
	assert.JSONEq(t, `{"mtls":{"enabled":true,"optional":false,"sanWhitelist":null,"hashWhitelist":["abababababababababababababababababababababababababababababababab"]}}`, stored(withHash))

	for name, id := range untouchedIDs {
		assert.JSONEq(t, untouched[name], stored(id), name)
	}
}
