// Explicit maintenance only: no default DSN, no implicit migration/backfill/vector reset.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func main() {
	reviewLegacy := flag.Bool("review-unmarked-legacy", false, "explicit operator acknowledgement: historical unmarked relation state reviewed against import/audit evidence")
	coverage := flag.Bool("coverage-links", false, "audit/recover verified importer chunk associations, default dry-run, max 100 chunks")
	provenanceFile := flag.String("provenance-file", "", "explicit audited orphan chunk mapping JSON; no inference by title")
	documentID := flag.String("document-id", "", "repair only this document; default dry-run")
	expectedHash := flag.String("expected-content-sha256", "", "required content guard when applying targeted repair")
	links := flag.Bool("product-links", false, "backfill reliable importer product-document relationships; dry-run by default")
	migrateLinks := flag.Bool("migrate-product-links", false, "apply additive product-document schema migration")
	migrate := flag.Bool("migrate", false, "apply only incremental evidence schema migration")
	backfill := flag.Bool("backfill", false, "backfill a bounded batch")
	dry := flag.Bool("dry-run", true, "preview backfill (default true)")
	limit := flag.Int("limit", 100, "maximum documents and product chunks per batch")
	afterDoc := flag.String("after-document", "", "exclusive document cursor")
	afterChunk := flag.String("after-chunk", "", "exclusive product chunk cursor")
	timeout := flag.Duration("timeout", 5*time.Minute, "maintenance timeout")
	flag.Parse()
	if (!*migrate && !*backfill && !*links && !*migrateLinks && *documentID == "" && !*coverage) || os.Getenv("MYSQL_DSN") == "" {
		fmt.Fprintln(os.Stderr, "explicit MYSQL_DSN and -migrate or -backfill required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	s, err := store.OpenMySQL(ctx, os.Getenv("MYSQL_DSN"))
	if err != nil {
		fail()
	}
	defer s.Close()
	if *coverage {
		if *migrate || *backfill || *links || *migrateLinks || *documentID != "" {
			fmt.Fprintln(os.Stderr, "coverage audit cannot combine with mutations/migrations")
			os.Exit(2)
		}
		report, e := s.AuditProductKnowledgeLinks(ctx, *dry, *limit, *afterChunk, *reviewLegacy)
		_ = json.NewEncoder(os.Stdout).Encode(report)
		if e != nil {
			fail()
		}
		return
	}
	if *documentID != "" {
		if *migrate || *backfill || *links || *migrateLinks {
			fmt.Fprintln(os.Stderr, "targeted repair cannot combine with batch operations")
			os.Exit(2)
		}
		var provenance []store.DocumentRepairChunk
		if *provenanceFile != "" {
			data, e := os.ReadFile(*provenanceFile)
			if e != nil {
				fail()
			}
			if json.Unmarshal(data, &provenance) != nil {
				fail()
			}
		}
		report, err := s.RepairKnowledgeDocument(ctx, *documentID, *expectedHash, !*dry, provenance...)
		_ = json.NewEncoder(os.Stdout).Encode(report)
		if err != nil {
			fail()
		}
		return
	}
	if *migrateLinks {
		if err := s.MigrateProductDocuments(ctx); err != nil {
			fail()
		}
		fmt.Println(`{"product_links_migration":"ok"}`)
	}
	if *links {
		stats, err := s.BackfillProductDocumentLinks(ctx, *dry, *limit, *afterDoc, *reviewLegacy)
		_ = json.NewEncoder(os.Stdout).Encode(stats)
		if err != nil {
			fail()
		}
	}
	if *migrate {
		if err := s.MigrateKnowledgeEvidence(ctx); err != nil {
			fail()
		}
		fmt.Println(`{"migration":"ok"}`)
	}
	if *backfill {
		stats, err := s.BackfillKnowledge(ctx, store.KnowledgeBackfillOptions{DryRun: *dry, Limit: *limit, AfterDocument: *afterDoc, AfterChunk: *afterChunk})
		_ = json.NewEncoder(os.Stdout).Encode(stats)
		if err != nil {
			fail()
		}
	}
}
func fail() {
	fmt.Fprintln(os.Stderr, "maintenance failed; verify schema, permissions and database connectivity (DSN omitted)")
	os.Exit(1)
}
