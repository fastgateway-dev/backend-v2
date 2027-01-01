package repository_test

import (
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Unlike the other sign-in tests, the tests in this file commit to the shared
// sso_config row. They put it back at the end, but not when they are killed
// halfway. So INTEGRATION_DB_URL must never point at a database that someone
// cares about.

// connection opens its own connection pool, so that two of them really compete
// for a lock.
func connection(t *testing.T) *gorm.DB {
	t.Helper()
	db := requirePostgres(t)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, pool.Close()) })
	return db
}

// committedSignIn prepares the stored settings and a user in their domain.
// Other connections must see them, so they are committed, and put back when the
// test ends. The domain is new, so no other user's sessions end.
func committedSignIn(t *testing.T, db *gorm.DB, cfg models.SSOConfig) (user uuid.UUID, domains pq.StringArray) {
	t.Helper()
	repo := repository.NewSSOConfigRepository(db)
	before := storedSSOConfig(t, db)
	providers, err := repo.ListJWTProviders()
	require.NoError(t, err)
	store := func(cfg models.SSOConfig) error {
		// UpdateColumns with Select writes every column as it is.
		return db.Model(&models.SSOConfig{}).Where("id = ?", before.ID).Select("*").UpdateColumns(cfg).Error
	}
	t.Cleanup(func() {
		assert.NoError(t, repo.UpdateJWT(before.JWTEnabled, providers, never))
		assert.NoError(t, store(before))
		assert.Equal(t, before, storedSSOConfig(t, db))
		assert.NoError(t, db.Exec(`DELETE FROM users WHERE id = ?`, user).Error)
	})

	domains = pq.StringArray{uuid.NewString() + ".example.com"}
	cfg.ID, cfg.Scopes, cfg.AllowedDomains = before.ID, pq.StringArray{"openid"}, domains
	require.NoError(t, store(cfg))
	return signInUser(t, db, "ana@"+domains[0], nil), domains
}

type signInSave func(r *repository.SSOConfigRepository, endForced endForcedRule) error

// overlap starts second while first is between its write and its commit, and
// returns when both are done. Each has its own connection.
func overlap(t *testing.T, rule endForcedRule, first, second signInSave) {
	t.Helper()
	observer := connection(t)
	a, b := repository.NewSSOConfigRepository(connection(t)), repository.NewSSOConfigRepository(connection(t))
	secondDone := make(chan error, 1)

	require.NoError(t, first(a, func(before, after *models.SSOConfig) bool {
		go func() { secondDone <- second(b, rule) }()
		assert.Eventually(t, func() bool {
			var waiting int64
			err := observer.Raw(`SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%sso_config%'`).Scan(&waiting).Error
			return err == nil && waiting == 1
		}, 10*time.Second, 5*time.Millisecond, "the second save waits for the first")
		return rule(before, after)
	}))
	require.NoError(t, <-secondDone)
}

// Two owners save different sections at the same time, and only the two
// together make Force SSO active, or only one of them does. Someone must end
// the password sessions, and only once.
func TestSSOConfigRepository_OverlappingSaves_EndSessionsOnce(t *testing.T) {
	// The real rule is mustEndForcedSessions in services, tested there.
	active := func(c *models.SSOConfig) bool { return c.ForceSSO && (c.Enabled || c.JWTEnabled) }
	becameActive := func(before, after *models.SSOConfig) bool { return active(after) && !active(before) }

	for _, tc := range []struct {
		name   string
		stored models.SSOConfig
		other  string
	}{
		{"all off, with OIDC", models.SSOConfig{}, "OIDC"},
		{"all off, with JWT", models.SSOConfig{}, "JWT"},
		{"OIDC already on, with JWT", models.SSOConfig{Enabled: true}, "JWT"},
	} {
		for _, policyFirst := range []bool{true, false} {
			name := tc.name + ", policy second"
			if policyFirst {
				name = tc.name + ", policy first"
			}
			t.Run(name, func(t *testing.T) {
				db := connection(t)
				user, domains := committedSignIn(t, db, tc.stored)
				var first signInSave = func(r *repository.SSOConfigRepository, rule endForcedRule) error {
					return r.UpdatePolicy(models.SignInPolicy{AllowedDomains: domains, ForceSSO: true}, rule)
				}
				var second signInSave = func(r *repository.SSOConfigRepository, rule endForcedRule) error {
					if tc.other == "JWT" {
						return r.UpdateJWT(true, []models.SignInJWTProvider{jwtProvider("one")}, rule)
					}
					_, err := r.UpdateOIDC(&models.SSOConfig{Enabled: true, ClientSecretEncrypted: "secret", Scopes: pq.StringArray{"openid"}}, rule)
					return err
				}
				if !policyFirst {
					first, second = second, first
				}

				overlap(t, becameActive, first, second)

				assert.Equal(t, 1, tokenVersion(t, db, user))
				assert.True(t, active(new(storedSSOConfig(t, db))), "no save undid the other")
			})
		}
	}
}

// A save that sends no secret, or only turns OIDC off, keeps the one that
// another owner is saving at the same time.
func TestSSOConfigRepository_OverlappingSaves_KeepTheNewSecret(t *testing.T) {
	newSecret := func(r *repository.SSOConfigRepository, rule endForcedRule) error {
		_, err := r.UpdateOIDC(&models.SSOConfig{Enabled: true, ClientID: "new-id", ClientSecretEncrypted: "new-secret", Scopes: pq.StringArray{"openid"}}, rule)
		return err
	}
	noSecret := func(r *repository.SSOConfigRepository, rule endForcedRule) error {
		_, err := r.UpdateOIDC(&models.SSOConfig{Enabled: true, ClientID: "other-id", Scopes: pq.StringArray{"openid"}}, rule)
		return err
	}
	for _, stored := range []string{"old-secret", ""} {
		t.Run("no secret sent, stored "+stored, func(t *testing.T) {
			db := connection(t)
			committedSignIn(t, db, models.SSOConfig{ClientSecretEncrypted: stored})
			overlap(t, never, newSecret, noSecret)
			got := storedSSOConfig(t, db)
			assert.Equal(t, "new-secret", got.ClientSecretEncrypted)
			assert.Equal(t, "other-id", got.ClientID)
		})
	}
	t.Run("turned off", func(t *testing.T) {
		db := connection(t)
		committedSignIn(t, db, models.SSOConfig{ClientSecretEncrypted: "old-secret"})
		overlap(t, never, newSecret, (*repository.SSOConfigRepository).DisableOIDC)
		got := storedSSOConfig(t, db)
		assert.Equal(t, "new-secret", got.ClientSecretEncrypted)
		assert.Equal(t, "new-id", got.ClientID)
		assert.False(t, got.Enabled)
	})
}

// Each save alone would be allowed: the first has a secret, and the second
// names the issuer that was stored when its owner opened the page. Together
// they would send the first one's secret to the second one's issuer.
func TestSSOConfigRepository_OverlappingSaves_NewSecretStaysWithItsIssuer(t *testing.T) {
	const oldIssuer, newIssuer = "https://old.example.com", "https://new.example.com"
	db := connection(t)
	committedSignIn(t, db, models.SSOConfig{IssuerURL: oldIssuer, ClientSecretEncrypted: "old-secret"})
	save := func(issuer, secret string) signInSave {
		return func(r *repository.SSOConfigRepository, rule endForcedRule) error {
			_, err := r.UpdateOIDC(&models.SSOConfig{Enabled: true, IssuerURL: issuer, ClientSecretEncrypted: secret, Scopes: pq.StringArray{"openid"}}, rule)
			return err
		}
	}

	overlap(t, never, save(newIssuer, "new-secret"), func(r *repository.SSOConfigRepository, rule endForcedRule) error {
		assert.ErrorIs(t, save(oldIssuer, "")(r, rule), repository.ErrIssuerNeedsSecret)
		return nil
	})

	got := storedSSOConfig(t, db)
	assert.Equal(t, newIssuer, got.IssuerURL)
	assert.Equal(t, "new-secret", got.ClientSecretEncrypted)
}
