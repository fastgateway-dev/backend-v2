package repository_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// signInTx opens a transaction that is rolled back when the test ends. The
// sso_config row is a singleton and ending sessions touches every user, so
// this is what keeps these tests from leaving anything behind. The
// repositories' own transactions become savepoints inside it.
func signInTx(t *testing.T) *gorm.DB {
	t.Helper()
	db := requirePostgres(t)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, pool.Close()) })
	tx := db.Begin()
	require.NoError(t, tx.Error)
	// Cleanups run last first, so this is before the pool closes.
	t.Cleanup(func() { assert.NoError(t, tx.Rollback().Error) })
	return tx
}

// seedSSOConfig gives every column of the sso_config row a value that is not
// its zero value, empties the provider list, and returns the stored row.
func seedSSOConfig(t *testing.T, db *gorm.DB) models.SSOConfig {
	t.Helper()
	require.NoError(t, db.Exec(`
		UPDATE sso_config SET
			enabled = true, provider_name = 'Seed', issuer_url = 'https://seed.example.com',
			client_id = 'seed-id', client_secret_encrypted = 'seed-secret', scopes = '{openid}',
			allowed_domains = '{seed.example.com}', allowed_emails = '{ana@seed.example.com}',
			auto_register = true, force_sso = true, jwt_enabled = true,
			updated_at = '2020-01-01T00:00:00Z'`).Error)
	require.NoError(t, db.Exec(`DELETE FROM sign_in_jwt_providers`).Error)
	return storedSSOConfig(t, db)
}

func storedSSOConfig(t *testing.T, db *gorm.DB) models.SSOConfig {
	t.Helper()
	cfg, err := repository.NewSSOConfigRepository(db).Get()
	require.NoError(t, err)
	return *cfg
}

// assertStored compares the whole sso_config row with want. updated_at must
// have moved on from the seeded one, and is otherwise left out. It is then set
// back, so that the next save has to write it too.
func assertStored(t *testing.T, db *gorm.DB, want models.SSOConfig) {
	t.Helper()
	got := storedSSOConfig(t, db)
	assert.True(t, got.UpdatedAt.After(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)), "updated_at is written")
	want.UpdatedAt = got.UpdatedAt
	assert.Equal(t, want, got)
	require.NoError(t, db.Exec(`UPDATE sso_config SET updated_at = '2020-01-01T00:00:00Z'`).Error)
}

func jwtProvider(name string) models.SignInJWTProvider {
	return models.SignInJWTProvider{
		Label:      name,
		Header:     "X-" + name,
		Issuer:     "https://" + name + ".example.com",
		Audience:   name + "-audience",
		JWKSURL:    "https://" + name + ".example.com/jwks",
		EmailClaim: name + "_email",
	}
}

func signInUser(t *testing.T, db *gorm.DB, email string, change func(*models.User)) uuid.UUID {
	t.Helper()
	id := uuid.New()
	hash := "hash"
	user := &models.User{
		ID: id, Username: "sign-in-" + id.String(), Email: email, PasswordHash: &hash,
		Role: models.UserRoleUser, IsActive: true, AuthProvider: "local",
	}
	if change != nil {
		change(user)
	}
	// Plain SQL, because Create skips false where the column has a default.
	require.NoError(t, db.Exec(`
		INSERT INTO users (id, username, email, password_hash, role, is_active, auth_provider)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, user.Username, user.Email, user.PasswordHash, user.Role, user.IsActive, user.AuthProvider).Error)
	return id
}

func tokenVersion(t *testing.T, db *gorm.DB, id uuid.UUID) int {
	t.Helper()
	user, err := repository.NewUserRepository(db).GetByID(id)
	require.NoError(t, err)
	return user.TokenVersion
}

// endForcedRule decides whether a save ends the forced sessions.
type endForcedRule = func(before, after *models.SSOConfig) bool

func always(_, _ *models.SSOConfig) bool { return true }
func never(_, _ *models.SSOConfig) bool  { return false }

// signInSaves runs each of the saves with valid values. Only
// UpdatePolicy uses the domains; the others must leave the stored ones alone.
var signInSaves = map[string]func(r *repository.SSOConfigRepository, domains pq.StringArray, endForced endForcedRule) error{
	"UpdateOIDC": func(r *repository.SSOConfigRepository, _ pq.StringArray, endForced endForcedRule) error {
		_, err := r.UpdateOIDC(&models.SSOConfig{ClientSecretEncrypted: "secret", Scopes: pq.StringArray{"openid"}}, endForced)
		return err
	},
	"DisableOIDC": func(r *repository.SSOConfigRepository, _ pq.StringArray, endForced endForcedRule) error {
		return r.DisableOIDC(endForced)
	},
	"UpdatePolicy": func(r *repository.SSOConfigRepository, domains pq.StringArray, endForced endForcedRule) error {
		return r.UpdatePolicy(models.SignInPolicy{AllowedDomains: domains, ForceSSO: true}, endForced)
	},
	"UpdateJWT": func(r *repository.SSOConfigRepository, _ pq.StringArray, endForced endForcedRule) error {
		return r.UpdateJWT(true, []models.SignInJWTProvider{jwtProvider("one")}, endForced)
	},
}

func TestSSOConfigRepository_EachSaveWritesOnlyItsOwnColumns(t *testing.T) {
	t.Run("one save after another", func(t *testing.T) {
		db := signInTx(t)
		repo := repository.NewSSOConfigRepository(db)
		want := seedSSOConfig(t, db)

		// The other sections' fields are set too, to prove they are ignored.
		saved, err := repo.UpdateOIDC(&models.SSOConfig{
			ID: uuid.New(), Enabled: true, ProviderName: "Okta", IssuerURL: "https://okta.example.com",
			ClientID: "id", ClientSecretEncrypted: "secret", Scopes: pq.StringArray{"openid", "email"},
			AllowedDomains: pq.StringArray{"wrong.example.com"}, AllowedEmails: pq.StringArray{"wrong@example.com"},
		}, never)
		require.NoError(t, err)
		assert.Equal(t, storedSSOConfig(t, db), *saved, "the whole row as saved")
		want.ProviderName, want.IssuerURL = "Okta", "https://okta.example.com"
		want.ClientID, want.ClientSecretEncrypted = "id", "secret"
		want.Scopes = pq.StringArray{"openid", "email"}
		assertStored(t, db, want)

		require.NoError(t, repo.DisableOIDC(never))
		want.Enabled = false
		assertStored(t, db, want)

		require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{
			AllowedDomains: pq.StringArray{"example.com", "example.org"},
			AllowedEmails:  pq.StringArray{"ana@example.com"},
			AutoRegister:   false,
			ForceSSO:       true,
		}, never))
		want.AllowedDomains = pq.StringArray{"example.com", "example.org"}
		want.AllowedEmails = pq.StringArray{"ana@example.com"}
		want.AutoRegister = false
		assertStored(t, db, want)

		require.NoError(t, repo.UpdateJWT(false, nil, never))
		want.JWTEnabled = false
		assertStored(t, db, want)
	})

	t.Run("zero values are written", func(t *testing.T) {
		db := signInTx(t)
		repo := repository.NewSSOConfigRepository(db)
		want := seedSSOConfig(t, db)

		// An empty secret is the exception: it keeps the stored one, and another
		// issuer needs one. See TestSSOConfigRepository_UpdateOIDC_NewIssuerNeedsASecret.
		_, err := repo.UpdateOIDC(&models.SSOConfig{ClientSecretEncrypted: "secret", Scopes: pq.StringArray{}}, never)
		require.NoError(t, err)
		want.Enabled, want.ClientSecretEncrypted = false, "secret"
		want.ProviderName, want.IssuerURL, want.ClientID = "", "", ""
		want.Scopes = pq.StringArray{}
		assertStored(t, db, want)

		require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{
			AllowedDomains: pq.StringArray{}, AllowedEmails: pq.StringArray{},
		}, never))
		want.AllowedDomains, want.AllowedEmails = pq.StringArray{}, pq.StringArray{}
		want.AutoRegister, want.ForceSSO = false, false
		assertStored(t, db, want)

		require.NoError(t, repo.UpdateJWT(false, []models.SignInJWTProvider{}, never))
		want.JWTEnabled = false
		assertStored(t, db, want)
	})
}

func TestSSOConfigRepository_SavesFailWithoutTheRow(t *testing.T) {
	for name, save := range signInSaves {
		t.Run(name, func(t *testing.T) {
			db := signInTx(t)
			user := signInUser(t, db, "ana@no-row.example.com", nil)
			require.NoError(t, db.Exec(`DELETE FROM sso_config`).Error)

			err := save(repository.NewSSOConfigRepository(db), nil, always)

			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			assert.Equal(t, 0, tokenVersion(t, db, user), "a failed save ends no session")
		})
	}
}

func TestSSOConfigRepository_UpdateJWT_ReplacesTheList(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewSSOConfigRepository(db)

	first := []models.SignInJWTProvider{jwtProvider("one"), jwtProvider("two"), jwtProvider("three")}
	first[0].Position = 7 // the order of the list decides, not this
	require.NoError(t, repo.UpdateJWT(true, first, never))
	assert.Equal(t, 7, first[0].Position, "the caller's list is not changed")

	one, two, three := jwtProvider("one"), jwtProvider("two"), jwtProvider("three")
	one.Position, two.Position, three.Position = 1, 2, 3
	got, err := repo.ListJWTProviders()
	require.NoError(t, err)
	assert.Equal(t, []models.SignInJWTProvider{one, two, three}, got)
	assert.True(t, storedSSOConfig(t, db).JWTEnabled)

	// Reordering reuses issuers the old list held.
	require.NoError(t, repo.UpdateJWT(true, []models.SignInJWTProvider{three, one}, never))
	three.Position, one.Position = 1, 2
	got, err = repo.ListJWTProviders()
	require.NoError(t, err)
	assert.Equal(t, []models.SignInJWTProvider{three, one}, got)

	require.NoError(t, repo.UpdateJWT(false, nil, never))
	got, err = repo.ListJWTProviders()
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestSSOConfigRepository_UpdateJWT_FailureKeepsEverything(t *testing.T) {
	var eleven []models.SignInJWTProvider
	for i := range 11 {
		eleven = append(eleven, jwtProvider(fmt.Sprintf("new%d", i+1)))
	}
	for name, refused := range map[string][]models.SignInJWTProvider{
		"an issuer used twice": {jwtProvider("three"), jwtProvider("three")},
		"11 providers":         eleven,
	} {
		t.Run(name, func(t *testing.T) {
			db := signInTx(t)
			repo := repository.NewSSOConfigRepository(db)
			user := signInUser(t, db, "ana@failed-save.example.com", nil)
			require.NoError(t, repo.UpdateJWT(false, []models.SignInJWTProvider{jwtProvider("one"), jwtProvider("two")}, never))
			before, err := repo.ListJWTProviders()
			require.NoError(t, err)
			require.Len(t, before, 2)

			// The failing insert is expected, so keep it out of the test output.
			quiet := repository.NewSSOConfigRepository(db.Session(&gorm.Session{Logger: logger.Discard}))
			require.Error(t, quiet.UpdateJWT(true, refused, always))

			after, err := repo.ListJWTProviders()
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.False(t, storedSSOConfig(t, db).JWTEnabled)
			assert.Equal(t, 0, tokenVersion(t, db, user))
		})
	}
}

func TestSSOConfigRepository_EndForced(t *testing.T) {
	owner := func(u *models.User) { u.Role = models.UserRoleOwner }

	for name, save := range signInSaves {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				domains   pq.StringArray
				endForced endForcedRule
				inDomain  int
				other     int
			}{
				{"only the allowed domains", pq.StringArray{"Forced.Example.com"}, always, 1, 0},
				{"everyone when the list is empty", pq.StringArray{}, always, 1, 1},
				{"everyone when the list is null", nil, always, 1, 1},
				{"nobody when the rule says no", nil, never, 0, 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := signInTx(t)
					repo := repository.NewSSOConfigRepository(db)
					require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{AllowedDomains: tc.domains}, never))

					covered := signInUser(t, db, "Ana@forced.EXAMPLE.com", nil)
					quoted := signInUser(t, db, `"ana@home"@forced.example.com`, nil)
					subdomain := signInUser(t, db, "ana@sub.forced.example.com", nil)
					other := signInUser(t, db, "forced.example.com@other.example.com", nil)
					coveredOwner := signInUser(t, db, "owner@forced.example.com", owner)

					require.NoError(t, save(repo, tc.domains, tc.endForced))

					assert.Equal(t, tc.inDomain, tokenVersion(t, db, covered), "in the domain, other case")
					assert.Equal(t, tc.inDomain, tokenVersion(t, db, quoted), "the domain is after the last @")
					assert.Equal(t, tc.other, tokenVersion(t, db, subdomain), "a subdomain is another domain")
					assert.Equal(t, tc.other, tokenVersion(t, db, other), "another domain")
					assert.Equal(t, 0, tokenVersion(t, db, coveredOwner), "owners are exempt")
				})
			}
		})
	}
}

// A save that cannot end the sessions is not kept either. A token_version at
// the largest integer makes raising it fail.
func TestSSOConfigRepository_EndForcedFailureUndoesTheSave(t *testing.T) {
	for name, save := range signInSaves {
		t.Run(name, func(t *testing.T) {
			db := signInTx(t)
			want := seedSSOConfig(t, db)
			user := signInUser(t, db, "ana@seed.example.com", nil)
			require.NoError(t, db.Exec(`UPDATE users SET token_version = 2147483647 WHERE id = ?`, user).Error)

			quiet := repository.NewSSOConfigRepository(db.Session(&gorm.Session{Logger: logger.Discard}))
			require.Error(t, save(quiet, want.AllowedDomains, always))

			assert.Equal(t, want, storedSSOConfig(t, db))
			providers, err := quiet.ListJWTProviders()
			require.NoError(t, err)
			assert.Empty(t, providers)
		})
	}
}

// The sessions to end are decided by the domains being saved, not by the ones
// they replace.
func TestSSOConfigRepository_UpdatePolicy_EndForcedUsesTheNewDomains(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewSSOConfigRepository(db)
	require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{AllowedDomains: pq.StringArray{"old.example.com"}}, never))
	before := signInUser(t, db, "ana@old.example.com", nil)
	after := signInUser(t, db, "ana@new.example.com", nil)

	require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{AllowedDomains: pq.StringArray{"new.example.com"}}, always))

	assert.Equal(t, 0, tokenVersion(t, db, before))
	assert.Equal(t, 1, tokenVersion(t, db, after))
}

// inDomains in services ignores the case of ASCII letters only, and this must
// end the sessions of the same people. For many databases, the lower case of
// the Kelvin sign (U+212A) is a k.
func TestSSOConfigRepository_EndForced_LookAlikeDomains(t *testing.T) {
	for _, tc := range []struct {
		name, domain      string
		inPlain, inKelvin int
	}{
		{"plain k", "KELVIN.example.com", 1, 0},
		{"Kelvin sign", "\u212AELVIN.example.com", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := signInTx(t)
			var lower string
			require.NoError(t, db.Raw(`SELECT lower(?)`, "\u212A").Scan(&lower).Error)
			require.Equal(t, "k", lower, "the test database must have a Unicode locale")
			plainUser, kelvinUser := signInUser(t, db, "Ana@Kelvin.example.com", nil), signInUser(t, db, "ana@\u212Aelvin.example.com", nil)

			require.NoError(t, repository.NewSSOConfigRepository(db).UpdatePolicy(
				models.SignInPolicy{AllowedDomains: pq.StringArray{tc.domain}}, always))

			assert.Equal(t, tc.inPlain, tokenVersion(t, db, plainUser))
			assert.Equal(t, tc.inKelvin, tokenVersion(t, db, kelvinUser))
		})
	}
}

// Otherwise an owner's session would be enough to have the stored secret sent
// to another server.
func TestSSOConfigRepository_UpdateOIDC_NewIssuerNeedsASecret(t *testing.T) {
	const seeded, other = "https://seed.example.com", "https://other.example.com"
	for _, tc := range []struct {
		name, stored, issuer, secret string
		want                         error
	}{
		{"new issuer without a secret", seeded, other, "", repository.ErrIssuerNeedsSecret},
		{"new issuer with a secret", seeded, other, "new-secret", nil},
		{"same issuer without a secret", seeded, seeded, "", nil},
		{"another path", seeded, seeded + "/", "", repository.ErrIssuerNeedsSecret},
		{"another case", seeded, "https://SEED.example.com", "", repository.ErrIssuerNeedsSecret},
		// An older release kept the space around it.
		{"same issuer, stored with space", " " + seeded + "\t", seeded, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := signInTx(t)
			repo := repository.NewSSOConfigRepository(db)
			seedSSOConfig(t, db)
			require.NoError(t, db.Exec(`UPDATE sso_config SET issuer_url = ?`, tc.stored).Error)
			before := storedSSOConfig(t, db)
			user := signInUser(t, db, "ana@seed.example.com", nil)

			saved, err := repo.UpdateOIDC(&models.SSOConfig{IssuerURL: tc.issuer, ClientSecretEncrypted: tc.secret,
				Scopes: pq.StringArray{"openid"}}, always)

			if tc.want != nil {
				assert.ErrorIs(t, err, tc.want)
				assert.Nil(t, saved)
				assert.Equal(t, before, storedSSOConfig(t, db))
				assert.Equal(t, 0, tokenVersion(t, db, user))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.issuer, saved.IssuerURL)
			wantSecret := tc.secret
			if wantSecret == "" {
				wantSecret = "seed-secret"
			}
			assert.Equal(t, wantSecret, saved.ClientSecretEncrypted)
		})
	}
}

func TestSSOConfigRepository_UpdateOIDC_NeedsASecret(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewSSOConfigRepository(db)
	seedSSOConfig(t, db)
	require.NoError(t, db.Exec(`UPDATE sso_config SET client_secret_encrypted = ''`).Error)
	want := storedSSOConfig(t, db)
	user := signInUser(t, db, "ana@seed.example.com", nil)

	saved, err := repo.UpdateOIDC(&models.SSOConfig{ProviderName: "Okta", Scopes: pq.StringArray{"openid"}}, always)

	assert.Nil(t, saved)
	assert.ErrorIs(t, err, repository.ErrNoClientSecret)
	assert.Equal(t, want, storedSSOConfig(t, db))
	assert.Equal(t, 0, tokenVersion(t, db, user))
}

// The rule gets the row before and after the save. Only the saved section
// differs between them.
func TestSSOConfigRepository_RuleSeesTheStoredRow(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewSSOConfigRepository(db)
	seeded := seedSSOConfig(t, db)
	calls := 0

	require.NoError(t, repo.UpdatePolicy(models.SignInPolicy{AllowedDomains: pq.StringArray{"new.example.com"}}, func(before, after *models.SSOConfig) bool {
		calls++
		assert.Equal(t, seeded, *before)
		want := seeded
		want.AllowedDomains, want.AllowedEmails = pq.StringArray{"new.example.com"}, nil
		want.AutoRegister, want.ForceSSO = false, false
		want.UpdatedAt = after.UpdatedAt
		assert.Equal(t, want, *after)
		return false
	}))

	assert.Equal(t, 1, calls)
}

func TestSSOConfigRepository_SavesNeedARule(t *testing.T) {
	for name, save := range signInSaves {
		t.Run(name, func(t *testing.T) {
			// Without a database: it fails before it writes anything.
			repo := repository.NewSSOConfigRepository(nil)
			assert.PanicsWithValue(t, "repository.SSOConfigRepository: a save needs a rule for ending sessions",
				func() { _ = save(repo, nil, nil) })
		})
	}
}

func TestUserRepository_FindByEmailFold(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewUserRepository(db)
	domain := "@" + uuid.NewString() + ".example.com"
	lower := signInUser(t, db, "ana"+domain, nil)
	signInUser(t, db, "anna"+domain, nil)

	ids := func(email string) []uuid.UUID {
		users, err := repo.FindByEmailFold(email)
		require.NoError(t, err)
		found := []uuid.UUID{}
		for _, u := range users {
			found = append(found, u.ID)
		}
		return found
	}

	assert.Equal(t, []uuid.UUID{lower}, ids("ANA"+domain))
	assert.Empty(t, ids("an_"+domain), "not a pattern match")

	mixed := signInUser(t, db, "Ana"+domain, nil)
	assert.ElementsMatch(t, []uuid.UUID{lower, mixed}, ids("ANA"+domain))
}

func TestUserRepository_ChangePassword(t *testing.T) {
	const oldHash, newHash = "old-hash", "new-hash"
	longAgo := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	// checked returns a stored user as the caller's checks saw it.
	checked := func(t *testing.T, db *gorm.DB) *models.User {
		t.Helper()
		id := signInUser(t, db, uuid.NewString()+"@example.com", func(u *models.User) {
			hash := oldHash
			u.PasswordHash = &hash
		})
		require.NoError(t, db.Exec("UPDATE users SET token_version = 3, updated_at = ? WHERE id = ?", longAgo, id).Error)
		user, err := repository.NewUserRepository(db).GetByID(id)
		require.NoError(t, err)
		require.Equal(t, 3, user.TokenVersion)
		return user
	}

	t.Run("unchanged account", func(t *testing.T) {
		db := signInTx(t)
		repo := repository.NewUserRepository(db)
		user, other := checked(t, db), checked(t, db)

		version, err := repo.ChangePassword(user, newHash)

		require.NoError(t, err)
		assert.Equal(t, 4, version)
		stored, err := repo.GetByID(user.ID)
		require.NoError(t, err)
		assert.True(t, stored.UpdatedAt.After(longAgo), "updated_at is written")
		want := *user
		hash := newHash
		want.PasswordHash, want.TokenVersion, want.UpdatedAt = &hash, 4, stored.UpdatedAt
		assert.Equal(t, want, *stored, "nothing else changes")
		untouched, err := repo.GetByID(other.ID)
		require.NoError(t, err)
		assert.Equal(t, other, untouched)
	})

	for name, change := range map[string]string{
		"password":    "password_hash = 'owner-hash'",
		"no password": "password_hash = NULL",
		"version":     "token_version = token_version + 1",
		"email":       "email = 'changed-' || email",
		"email case":  "email = upper(email)",
		"inactive":    "is_active = false",
	} {
		t.Run("changed: "+name, func(t *testing.T) {
			db := signInTx(t)
			repo := repository.NewUserRepository(db)
			user := checked(t, db)
			require.NoError(t, db.Exec("UPDATE users SET "+change+" WHERE id = ?", user.ID).Error)
			before, err := repo.GetByID(user.ID)
			require.NoError(t, err)

			_, err = repo.ChangePassword(user, newHash)

			assert.ErrorIs(t, err, repository.ErrUserChanged)
			after, err := repo.GetByID(user.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}

	t.Run("deleted", func(t *testing.T) {
		db := signInTx(t)
		repo := repository.NewUserRepository(db)
		user := checked(t, db)
		require.NoError(t, repo.Delete(user.ID))

		_, err := repo.ChangePassword(user, newHash)

		assert.ErrorIs(t, err, repository.ErrUserChanged)
	})

	t.Run("a database error is not a changed account", func(t *testing.T) {
		db := signInTx(t)
		user := checked(t, db)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := repository.NewUserRepository(db.WithContext(ctx)).ChangePassword(user, newHash)

		require.Error(t, err)
		assert.NotErrorIs(t, err, repository.ErrUserChanged)
	})
}

func TestUserRepository_CountPasswordOwners(t *testing.T) {
	empty := ""
	for _, tc := range []struct {
		name   string
		change func(*models.User)
		counts int
	}{
		{"active owner with a password", func(*models.User) {}, 1},
		{"created by a JWT, given a password", func(u *models.User) { u.AuthProvider = "jwt" }, 1},
		{"not an owner", func(u *models.User) { u.Role = models.UserRoleUser }, 0},
		{"deactivated", func(u *models.User) { u.IsActive = false }, 0},
		{"no password", func(u *models.User) { u.PasswordHash = nil }, 0},
		{"blank password hash", func(u *models.User) { u.PasswordHash = &empty }, 0},
		{"linked to OIDC", func(u *models.User) { u.AuthProvider = "oidc" }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := signInTx(t)
			repo := repository.NewUserRepository(db)
			before, err := repo.CountPasswordOwners()
			require.NoError(t, err)

			signInUser(t, db, uuid.NewString()+"@example.com", func(u *models.User) {
				u.Role = models.UserRoleOwner
				tc.change(u)
			})

			after, err := repo.CountPasswordOwners()
			require.NoError(t, err)
			assert.Equal(t, tc.counts, after-before)
		})
	}
}

func TestTeamEmailInviteRepository_IgnoresCase(t *testing.T) {
	db := signInTx(t)
	repo := repository.NewTeamEmailInviteRepository(db)
	inviter := signInUser(t, db, uuid.NewString()+"@example.com", nil)
	team := &models.Team{ID: uuid.New(), Name: "sign-in-" + uuid.NewString()}
	require.NoError(t, db.Create(team).Error)
	domain := "@" + uuid.NewString() + ".example.com"
	for _, name := range []string{"Ana", "ben"} {
		require.NoError(t, repo.Create(&models.TeamEmailInvite{
			ID: uuid.New(), TeamID: team.ID, Email: name + domain, InvitedBy: inviter,
		}))
	}

	invites, err := repo.GetByEmail("aNA" + domain)
	require.NoError(t, err)
	require.Len(t, invites, 1)
	assert.Equal(t, "Ana"+domain, invites[0].Email)
}
