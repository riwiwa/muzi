// Package dbtest sets up a real PostgreSQL database for integration tests. Tests using it are
// skipped unless MUZI_TEST_DATABASE_URL points at a throwaway database, since they create tables
// and write data. CI runs them against a PostgreSQL service.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"sync"
	"testing"

	"muzi/db"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	once     sync.Once
	setupErr error
)

// Connects db.Pool to the test database and creates the schema (once per test binary), or skips
// the test when MUZI_TEST_DATABASE_URL isn't set
func Setup(t *testing.T) {
	t.Helper()
	url := os.Getenv("MUZI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MUZI_TEST_DATABASE_URL not set")
	}
	once.Do(func() {
		pool, err := pgxpool.New(context.Background(), url)
		if err != nil {
			setupErr = err
			return
		}
		db.Pool = pool
		setupErr = WithSchemaLock(pool, func() error {
			if err := db.CreateAllTables(); err != nil {
				return err
			}
			return db.RunMigrations()
		})
	})
	if setupErr != nil {
		t.Fatal(setupErr)
	}
}

// Test packages run as separate processes at the same time. Schema setup takes this lock
// exclusively, and each process then holds it shared while its tests run, so setup never runs
// while another package's tests are writing: PostgreSQL rejects concurrent creation of the same
// table, and ALTER TABLE among other tests' transactions can deadlock.
const schemaLockKey = 7243817

// Runs fn holding the schema lock exclusively, then holds the lock shared until the process
// exits, on a connection it never gives back to the pool
func WithSchemaLock(pool *pgxpool.Pool, fn func() error) error {
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", schemaLockKey); err != nil {
		conn.Release()
		return err
	}
	err = fn()
	conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", schemaLockKey)
	if err != nil {
		conn.Release()
		return err
	}
	_, err = conn.Exec(ctx, "SELECT pg_advisory_lock_shared($1)", schemaLockKey)
	return err
}

// Creates a user with a unique name, so tests (and test packages running in parallel) don't
// collide. Returns its id and username.
func CreateUser(t *testing.T) (int, string) {
	t.Helper()
	b := make([]byte, 6)
	rand.Read(b)
	username := "test_" + hex.EncodeToString(b)
	var id int
	err := db.Pool.QueryRow(context.Background(),
		"INSERT INTO users (username, password) VALUES ($1, 'unused') RETURNING pk", username).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id, username
}
