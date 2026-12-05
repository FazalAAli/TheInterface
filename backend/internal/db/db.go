package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"backend/migrations"

	"github.com/pressly/goose/v3"

	_ "modernc.org/sqlite"
)

// Pool is the database handle attached to the app. Aliased so callers depend on
// this package rather than the concrete driver type.
type Pool = sql.DB

// New opens a SQLite file in WAL mode with a busy timeout (the transcription worker, meeting
// finalizers and the web API write concurrently) and verifies it with a ping.
func New(ctx context.Context, dsn string) (*Pool, error) {
	if dsn == "" {
		return nil, fmt.Errorf("DATABASE_URL is not set")
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	conn, err := sql.Open("sqlite", dsn+sep+"_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}
	return conn, nil
}

// Migrate applies all pending goose migrations. Used at startup and by tests
// (sql.Open("sqlite", ":memory:") + SetMaxOpenConns(1) + Migrate).
func Migrate(conn *Pool) error {
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		return err
	}
	return goose.Up(conn, ".")
}
