package database

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

const (
	secretHash  = "$2a$10$secret-hash"
	secretEmail = "secret@example.com"
)

// statements are the ways in which the repositories send values.
var statements = map[string]struct {
	run  func(db *gorm.DB) error
	want string // in the logged SQL
}{
	"raw Exec": {func(db *gorm.DB) error {
		return db.Exec(`UPDATE users SET password_hash = ? WHERE email = ?`, secretHash, secretEmail).Error
	}, `UPDATE users SET password_hash = $1`},
	"raw Scan": {func(db *gorm.DB) error {
		var id string
		return db.Raw(`SELECT id FROM users WHERE password_hash = ? AND email = ?`, secretHash, secretEmail).Scan(&id).Error
	}, `SELECT id FROM users WHERE password_hash = $1`},
	"Create": {func(db *gorm.DB) error {
		return db.Create(&models.User{ID: uuid.New(), Email: secretEmail, PasswordHash: new(secretHash)}).Error
	}, `INSERT INTO "users"`},
	"Updates with a map": {func(db *gorm.DB) error {
		return db.Model(&models.User{}).Where("email = ?", secretEmail).
			Updates(map[string]any{"password_hash": secretHash, "token_version": gorm.Expr("token_version + ?", 1)}).Error
	}, `UPDATE "users" SET "password_hash"=$1`},
	"Find": {func(db *gorm.DB) error {
		var users []models.User
		return db.Where("email = ?", secretEmail).Or("password_hash IN ?", []string{secretHash}).Find(&users).Error
	}, `SELECT * FROM "users" WHERE email = $1`},
	"Delete": {func(db *gorm.DB) error {
		return db.Delete(&models.User{}, "email = ? AND password_hash = ?", secretEmail, secretHash).Error
	}, `DELETE FROM "users" WHERE email = $1`},
}

// fakeServer answers every statement with no rows, after a delay, or with err.
type fakeServer struct {
	delay time.Duration
	err   error
}

func (s fakeServer) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s fakeServer) Driver() driver.Driver                        { return nil }
func (s fakeServer) Prepare(string) (driver.Stmt, error)          { return nil, errors.ErrUnsupported }
func (s fakeServer) Begin() (driver.Tx, error)                    { return nil, errors.ErrUnsupported }
func (s fakeServer) Close() error                                 { return nil }

func (s fakeServer) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	time.Sleep(s.delay)
	return driver.RowsAffected(0), s.err
}

func (s fakeServer) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	time.Sleep(s.delay)
	return noRows{}, s.err
}

type noRows struct{}

func (noRows) Columns() []string         { return []string{"id"} }
func (noRows) Close() error              { return nil }
func (noRows) Next([]driver.Value) error { return io.EOF }

func TestLogger_LeavesValuesOut(t *testing.T) {
	errFailed := errors.New("the statement failed")
	for _, tc := range []struct {
		name   string
		server fakeServer
		want   string
	}{
		{"every statement is logged", fakeServer{}, "[rows:"},
		{"slow", fakeServer{delay: 210 * time.Millisecond}, "SLOW SQL >= 200ms"},
		{"failing", fakeServer{err: errFailed}, errFailed.Error()},
	} {
		for name, statement := range statements {
			t.Run(tc.name+": "+name, func(t *testing.T) {
				var out bytes.Buffer
				db, err := gorm.Open(postgres.New(postgres.Config{Conn: sql.OpenDB(tc.server)}),
					&gorm.Config{Logger: newLogger(log.New(&out, "", 0)), SkipDefaultTransaction: true})
				require.NoError(t, err)

				assert.ErrorIs(t, statement.run(db), tc.server.err)

				assert.Contains(t, out.String(), tc.want)
				assert.Contains(t, out.String(), statement.want)
				assert.NotContains(t, out.String(), secretHash)
				assert.NotContains(t, out.String(), secretEmail)
			})
		}
	}
}

// Connect is what the server uses, and Postgres writes its own error texts.
func TestConnect_LeavesValuesOutOfTheLog(t *testing.T) {
	url := os.Getenv("INTEGRATION_DB_URL")
	if url == "" {
		t.Skip("INTEGRATION_DB_URL not set; skipping Postgres integration test")
	}
	// The logger keeps the standard output of the moment it is made.
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = out
	db, err := Connect(url)
	os.Stdout = stdout
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, pool.Close())
		assert.NoError(t, out.Close())
	})
	logged := func() string {
		_, err := out.Seek(0, io.SeekStart)
		require.NoError(t, err)
		text, err := io.ReadAll(out)
		require.NoError(t, err)
		return string(text)
	}

	var got string
	require.NoError(t, db.Raw(`SELECT ?::text FROM pg_sleep(0.21)`, secretHash).Scan(&got).Error)
	assert.Equal(t, secretHash, got)
	assert.Contains(t, logged(), "SLOW SQL >= 200ms")

	// The second user breaks a unique constraint, which undoes the first.
	user := func() models.User {
		return models.User{ID: uuid.New(), Username: uuid.NewString(), Email: secretEmail, PasswordHash: new(secretHash), Role: models.UserRoleUser}
	}
	require.Error(t, db.Create(&[]models.User{user(), user()}).Error)
	assert.Contains(t, logged(), "duplicate key value")

	assert.NotContains(t, logged(), secretHash)
	assert.NotContains(t, logged(), secretEmail)
}
