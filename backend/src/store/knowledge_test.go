package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

// Fault driver exercises database/sql QueryContext, conversion/Scan, and mid-read errors.
type knowledgeFaultConnector struct {
	query func(string) (driver.Rows, error)
}

func (c knowledgeFaultConnector) Connect(context.Context) (driver.Conn, error) {
	return knowledgeFaultConn{c.query}, nil
}
func (c knowledgeFaultConnector) Driver() driver.Driver { return knowledgeFaultDriver{} }

type knowledgeFaultDriver struct{}

func (knowledgeFaultDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("use connector")
}

type knowledgeFaultConn struct {
	query func(string) (driver.Rows, error)
}

func (c knowledgeFaultConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c knowledgeFaultConn) Close() error                        { return nil }
func (c knowledgeFaultConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c knowledgeFaultConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.query(q)
}

type knowledgeFaultRows struct {
	data     [][]driver.Value
	nextErr  error
	closeErr error
	pos      int
}

func (r *knowledgeFaultRows) Columns() []string {
	return []string{"id", "title", "snippet", "source", "content", "document_id", "chunk_index", "content_origin"}
}
func (r *knowledgeFaultRows) Close() error { return r.closeErr }
func (r *knowledgeFaultRows) Next(dest []driver.Value) error {
	if r.pos < len(r.data) {
		copy(dest, r.data[r.pos])
		r.pos++
		return nil
	}
	if r.nextErr != nil {
		return r.nextErr
	}
	return io.EOF
}
func knowledgeRow(index driver.Value) []driver.Value {
	return []driver.Value{"ck1", "外观", "预览", "doc1", strings.Repeat("外", 399) + "整鞋保修两年，鞋带仅保修三个月", "doc1", index, "document"}
}

type knowledgeFakeVector struct {
	configured, ready bool
	hits              []rag.SearchHit
	err               error
	called            bool
}

func (v *knowledgeFakeVector) Configured() bool { return v.configured }
func (v *knowledgeFakeVector) Enabled() bool    { return v.ready }
func (v *knowledgeFakeVector) SearchKnowledge(context.Context, string, int) ([]rag.SearchHit, error) {
	v.called = true
	return v.hits, v.err
}

func TestKnowledgeSQLFaultStates(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		rows       *knowledgeFaultRows
		err        error
	}{
		{name: "query", code: "sql_query_failed", err: errors.New("private sql error secret")},
		{name: "scan", code: "sql_scan_failed", rows: &knowledgeFaultRows{data: [][]driver.Value{knowledgeRow("not-an-int")}}},
		{name: "read_interrupt", code: "sql_rows_failed", rows: &knowledgeFaultRows{data: [][]driver.Value{knowledgeRow(int64(0))}, nextErr: errors.New("read interrupted")}},
		{name: "close", code: "sql_rows_failed", rows: &knowledgeFaultRows{closeErr: errors.New("close interrupted")}},
		{name: "healthy_empty", rows: &knowledgeFaultRows{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(knowledgeFaultConnector{query: func(string) (driver.Rows, error) { return tc.rows, tc.err }})
			defer db.Close()
			s := NewMySQLStore(db)
			got, err := s.SearchKnowledgeByPlan(context.Background(), rag.DefaultRetrievalPlan("鞋带"))
			if tc.code == "" {
				if err != nil || got.ExecutionStatus != "ok" || got.EvidenceStatus != "no_match" {
					t.Fatalf("%+v %v", got, err)
				}
			} else {
				if err == nil || got.ExecutionStatus != "error" || got.EvidenceStatus != "unknown" || got.Channels["keyword"].Code != tc.code || len(got.Items) != 0 {
					t.Fatalf("%+v %v", got, err)
				}
			}
			snapshot, _ := json.Marshal(map[string]any{"execution_status": got.ExecutionStatus, "evidence_status": got.EvidenceStatus, "channels": got.Channels})
			t.Logf("retrieval_status=%s", snapshot)
			if got.Channels["vector"].Status != "disabled" {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestKnowledgeHybridDegradation(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		keywordErr, hydrateErr, vectorErr  bool
		missing, emptyKeyword, emptyVector bool
		want, code                         string
	}{
		{name: "keyword_failed_vector_hydrated", keywordErr: true, want: "degraded"},
		{name: "vector_failed_keyword_usable", vectorErr: true, want: "degraded", code: "embedding_failed"},
		{name: "vector_failed_keyword_empty", vectorErr: true, emptyKeyword: true, want: "degraded"},
		{name: "hydrate_query_failed", hydrateErr: true, want: "degraded"},
		{name: "hydrate_missing", missing: true, want: "degraded"},
		{name: "all_paths_failed", keywordErr: true, hydrateErr: true, want: "error"},
		{name: "healthy_empty_vector_but_keyword_failed", keywordErr: true, emptyVector: true, want: "degraded"},
		{name: "same_chunk_both_paths", want: "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(knowledgeFaultConnector{query: func(q string) (driver.Rows, error) {
				hydrate := strings.Contains(q, "WHERE chunk_id IN")
				if (hydrate && tc.hydrateErr) || (!hydrate && tc.keywordErr) {
					return nil, errors.New("injected query failure")
				}
				if (hydrate && tc.missing) || (!hydrate && tc.emptyKeyword) {
					return &knowledgeFaultRows{}, nil
				}
				return &knowledgeFaultRows{data: [][]driver.Value{knowledgeRow(int64(0))}}, nil
			}})
			defer db.Close()
			v := &knowledgeFakeVector{configured: true, ready: true, hits: []rag.SearchHit{{ID: "ck1"}}}
			if tc.emptyVector {
				v.hits = nil
			}
			if tc.vectorErr {
				v.err = &rag.SearchStageError{Code: "embedding_failed", Err: errors.New("secret")}
			}
			result, err := NewMySQLStore(db).searchKnowledgeByPlan(context.Background(), rag.DefaultRetrievalPlan("鞋带"), v)
			if result.ExecutionStatus != tc.want || (err != nil) != (tc.want == "error") || !v.called {
				t.Fatalf("%+v %v", result, err)
			}
			snapshot, _ := json.Marshal(map[string]any{"execution_status": result.ExecutionStatus, "evidence_status": result.EvidenceStatus, "channels": result.Channels, "evidence_count": len(result.Items)})
			t.Logf("retrieval_status=%s", snapshot)
			if len(result.Items) > 1 {
				t.Fatal("duplicate chunks survived merge")
			}
			if tc.want != "ok" && result.EvidenceStatus != "unknown" {
				t.Fatal("failure reported as no_match")
			}
			if tc.code != "" && result.Channels["vector"].Code != tc.code {
				t.Fatalf("%+v", result)
			}
			if tc.emptyVector && result.Channels["hydrate"].Status != "skipped" {
				t.Fatal("empty vector search should skip hydrate")
			}
			if tc.missing && result.Channels["hydrate"].Code != "hydrate_missing_chunks" {
				t.Fatal("missing vector ID swallowed")
			}
		})
	}
}
func TestKnowledgeVectorDisabledAndNotReady(t *testing.T) {
	for _, configured := range []bool{false, true} {
		db := sql.OpenDB(knowledgeFaultConnector{query: func(string) (driver.Rows, error) {
			return &knowledgeFaultRows{data: [][]driver.Value{knowledgeRow(int64(0))}}, nil
		}})
		v := &knowledgeFakeVector{configured: configured}
		result, err := NewMySQLStore(db).searchKnowledgeByPlan(context.Background(), rag.DefaultRetrievalPlan("鞋带"), v)
		db.Close()
		want := "disabled"
		if configured {
			want = "error"
		}
		if err != nil || len(result.Items) != 1 || result.Channels["vector"].Status != want || v.called {
			t.Fatalf("%+v %v", result, err)
		}
	}
}

func TestKnowledgeHydrateScanAndReadErrors(t *testing.T) {
	for _, code := range []string{"sql_scan_failed", "sql_rows_failed"} {
		t.Run(code, func(t *testing.T) {
			db := sql.OpenDB(knowledgeFaultConnector{query: func(q string) (driver.Rows, error) {
				if !strings.Contains(q, "WHERE chunk_id IN") {
					return nil, errors.New("keyword unavailable")
				}
				rows := &knowledgeFaultRows{data: [][]driver.Value{knowledgeRow(int64(0))}}
				if code == "sql_scan_failed" {
					rows.data[0][6] = "invalid index"
				} else {
					rows.nextErr = errors.New("hydrate read interrupted")
				}
				return rows, nil
			}})
			defer db.Close()
			v := &knowledgeFakeVector{configured: true, ready: true, hits: []rag.SearchHit{{ID: "ck1"}}}
			result, err := NewMySQLStore(db).searchKnowledgeByPlan(context.Background(), rag.DefaultRetrievalPlan("鞋带"), v)
			if err == nil || result.ExecutionStatus != "error" || result.Channels["hydrate"].Code != code || len(result.Items) != 0 {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
}
