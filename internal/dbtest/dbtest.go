// Package dbtest opens a fresh, migrated ledger database for one test, on
// each engine the run can reach. Only tests import it.
//
// The migrations are read from the module's own migrations/ directory on
// disk. SQLite is a file in the test's own directory. Postgres is a new
// database on the server USAGE_ACCOUNTING_TEST_POSTGRES_DSN names, dropped
// afterwards. A run without it skips Postgres and says so.
package dbtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lib/pq"
	_ "modernc.org/sqlite" // the SQLite driver, which sdk/moduledb leaves to the module

	"github.com/prusa3d/prusa-connect/sdk/moduledb"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
)

// PostgresDSNEnv names the Postgres server the tests may create databases on.
const PostgresDSNEnv = "USAGE_ACCOUNTING_TEST_POSTGRES_DSN"

// Engine makes a fresh, migrated database of one engine.
type Engine struct {
	Name wirerpc.DatabaseEngine
	Open func(tb testing.TB) *sql.DB
}

// Engines answers SQLite, and Postgres when the run names a server.
func Engines(tb testing.TB) []Engine {
	tb.Helper()

	out := []Engine{{Name: wirerpc.DatabaseSQLite, Open: func(tb testing.TB) *sql.DB {
		tb.Helper()

		return open(tb, wirerpc.DatabaseGrant{
			Engine: wirerpc.DatabaseSQLite, DSN: filepath.Join(tb.TempDir(), "database.sqlite"),
		})
	}}}

	dsn := os.Getenv(PostgresDSNEnv)
	if dsn == "" {
		tb.Logf("postgres skipped: %s is empty", PostgresDSNEnv)

		return out
	}

	return append(out, Engine{Name: wirerpc.DatabasePostgres, Open: func(tb testing.TB) *sql.DB {
		tb.Helper()

		return open(tb, postgresGrant(tb, dsn))
	}})
}

// Each runs one case on every engine, as a subtest named after the engine.
func Each(t *testing.T, run func(t *testing.T, db *sql.DB)) {
	t.Helper()

	for _, engine := range Engines(t) {
		t.Run(string(engine.Name), func(t *testing.T) { run(t, engine.Open(t)) })
	}
}

func schema() moduledb.Schema {
	_, here, _, _ := runtime.Caller(0)

	return moduledb.Schema{Migrations: os.DirFS(filepath.Join(filepath.Dir(here), "..", ".."))}
}

func open(tb testing.TB, grant wirerpc.DatabaseGrant) *sql.DB {
	tb.Helper()

	db, _, err := moduledb.Open(context.Background(), grant, schema())
	if err != nil {
		tb.Fatalf("open %s: %v", grant, err)
	}

	tb.Cleanup(func() { _ = db.Close() })

	return db
}

// postgresGrant creates a database of the case's own and drops it afterwards.
func postgresGrant(tb testing.TB, dsn string) wirerpc.DatabaseGrant {
	tb.Helper()

	server, err := url.Parse(dsn)
	if err != nil || server.Scheme == "" {
		tb.Fatalf("%s must be a postgres:// URL", PostgresDSNEnv)
	}

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		tb.Fatalf("reach the postgres server: %v", err)
	}

	name := "usageaccountingtest_" + strings.ToLower(rand.Text())[:12]

	// The name is made here and quoted. CREATE DATABASE takes no parameter.
	if _, err = admin.ExecContext(context.Background(), "CREATE DATABASE "+pq.QuoteIdentifier(name)); err != nil {
		tb.Fatalf("create database %s: %v", name, err)
	}

	tb.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(),
			"DROP DATABASE IF EXISTS "+pq.QuoteIdentifier(name)+" WITH (FORCE)")
		_ = admin.Close()
	})

	server.Path = "/" + name

	return wirerpc.DatabaseGrant{Engine: wirerpc.DatabasePostgres, DSN: server.String()}
}
