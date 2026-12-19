package db

import (
	"context"
	"testing"
)

// On the cluster DATABASE_URL has no password and PGPASSWORD supplies it
// (libpq convention). pgx's ParseConfig, which Open uses, honours it.
func TestOpenUsesPGPASSWORD(t *testing.T) {
	t.Setenv("PGPASSWORD", "from-env")
	t.Setenv("PGPASSFILE", "/nonexistent")

	pool, err := Open(context.Background(), "postgres://aichat@db.example:5432/aichat?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pool.Config().ConnConfig.Password; got != "from-env" {
		t.Fatalf("password from PGPASSWORD = %q", got)
	}

	// A password in the URL wins over PGPASSWORD.
	pool2, err := Open(context.Background(), "postgres://aichat:in-url@db.example:5432/aichat?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool2.Close()
	if got := pool2.Config().ConnConfig.Password; got != "in-url" {
		t.Fatalf("URL password = %q", got)
	}
}
