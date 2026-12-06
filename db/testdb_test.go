package db

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	testDBOnce sync.Once
	testDBErr  error
)

// Connects Pool to the database in MUZI_TEST_DATABASE_URL and sets up the schema (once per test
// binary), or skips the test when it isn't set. Use a throwaway database: tests create and change
// tables. (Other packages use internal/dbtest, which imports this package and so can't be used
// from inside it.)
func useTestDB(t *testing.T) {
	t.Helper()
	url := os.Getenv("MUZI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MUZI_TEST_DATABASE_URL not set")
	}
	testDBOnce.Do(func() {
		pool, err := pgxpool.New(context.Background(), url)
		if err != nil {
			testDBErr = err
			return
		}
		Pool = pool
		// migrations too, before any test writes, since they may change other tests' data
		testDBErr = withSchemaLock(pool, func() error {
			if err := CreateAllTables(); err != nil {
				return err
			}
			return RunMigrations()
		})
	})
	if testDBErr != nil {
		t.Fatal(testDBErr)
	}
}

// As internal/dbtest's WithSchemaLock: schema setup holds the lock exclusively, then the process
// holds it shared while its tests run, so other packages never set up the schema meanwhile
func withSchemaLock(pool *pgxpool.Pool, fn func() error) error {
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(7243817)"); err != nil {
		conn.Release()
		return err
	}
	err = fn()
	conn.Exec(ctx, "SELECT pg_advisory_unlock(7243817)")
	if err != nil {
		conn.Release()
		return err
	}
	_, err = conn.Exec(ctx, "SELECT pg_advisory_lock_shared(7243817)")
	return err
}
