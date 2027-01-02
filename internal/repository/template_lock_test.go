package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// lockServer stands in for Postgres. Its answer to the lock query can't be
// read, as when the request is cancelled just after the lock is granted.
type lockServer struct{ closed int }

func (s *lockServer) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *lockServer) Driver() driver.Driver                        { return nil }
func (s *lockServer) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (s *lockServer) Begin() (driver.Tx, error)                    { return nil, driver.ErrSkip }
func (s *lockServer) Close() error                                 { s.closed++; return nil }
func (s *lockServer) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return cancelledRows{}, nil
}

type cancelledRows struct{}

func (cancelledRows) Columns() []string         { return []string{"locked"} }
func (cancelledRows) Close() error              { return nil }
func (cancelledRows) Next([]driver.Value) error { return context.Canceled }

// The lock belongs to the connection, so a connection that may have it must
// not go back to the pool.
func TestWithTemplateLock_UnreadableAnswerClosesTheConnection(t *testing.T) {
	server := &lockServer{}
	pool := sql.OpenDB(server)
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{DisableAutomaticPing: true})
	require.NoError(t, err)
	err = NewDynamicModuleRepository(db).WithTemplateLock(context.Background(), uuid.New(), func() error { t.Error("ran without the lock"); return nil })
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, server.closed)
}
