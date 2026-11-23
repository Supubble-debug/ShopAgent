// Package ragtest provisions a fresh database only when an explicit test DSN is set.
package ragtest

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func Open(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("SHOPAGENT_RAG_TEST_DSN")
	if dsn == "" {
		t.Skip("SHOPAGENT_RAG_TEST_DSN not set: isolated MySQL integration test")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	if !strings.HasPrefix(cfg.DBName, "rag_phase1_test") {
		t.Fatal("test DB name must begin rag_phase1_test")
	}
	cfg.ParseTime = true
	cfg.DBName = ""
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("open isolated MySQL failed")
	}
	name := fmt.Sprintf("rag_phase1_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err = admin.Exec("CREATE DATABASE " + name + " CHARACTER SET utf8mb4"); err != nil {
		admin.Close()
		t.Fatalf("create isolated test DB: %v", err)
	}
	cfg.DBName = name
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("open test database failed")
	}
	t.Cleanup(func() { db.Close(); _, _ = admin.Exec("DROP DATABASE " + name); admin.Close() })
	_, file, _, _ := runtime.Caller(0)
	schema, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../migrations/001_mysql_schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{}
	for _, line := range strings.Split(string(schema), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			lines = append(lines, line)
		}
	}
	for _, stmt := range strings.Split(strings.Join(lines, "\n"), ";") {
		if strings.TrimSpace(stmt) != "" {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("isolated schema: %v", err)
			}
		}
	}
	for _, table := range []string{"knowledge_chunks", "knowledge_documents"} {
		if _, err := db.Exec("DELETE FROM " + table); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// ApplyMigration uses one connection because MySQL PREPARE variables are session scoped.
func ApplyMigration(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	lines := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			lines = append(lines, line)
		}
	}
	for _, stmt := range strings.Split(strings.Join(lines, "\n"), ";") {
		if strings.TrimSpace(stmt) != "" {
			if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
				t.Fatalf("incremental SQL: %v", err)
			}
		}
	}
}
