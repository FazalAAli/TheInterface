package db

import (
	"database/sql"
	"testing"
)

func TestMigrate(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := Migrate(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO meetings (start_ms, source, status) VALUES (1, 'web', 'recording')"); err != nil {
		t.Fatal(err)
	}
}
