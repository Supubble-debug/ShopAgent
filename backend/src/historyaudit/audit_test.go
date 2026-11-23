package historyaudit

import (
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/src/memorytext"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SYNTHETIC tail constraints; these are not real user failures.
func TestAuditExactTruncationAndWindow(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	records := []Record{}
	for i, tail := range []string{"预算不超过300元", "不要红色", "最终结论：选第二个", "商品顺序 p_2,p_1", "动作尚未完成"} {
		records = append(records, Record{RunID: string(rune('a' + i)), AccountID: "evaluation-looking-name", SessionID: "s", Query: " \t" + strings.Repeat("需", 400) + tail + "\n", Answer: strings.Repeat("答", 1200) + tail, CreatedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	records = append(records, Record{RunID: "old", AccountID: "a", SessionID: "s", Query: "short", Answer: "short", CreatedAt: now.Add(-25 * time.Hour)})
	report := Build(records, map[string]Evidence{"a": {Origin: "evaluation", Path: "synthetic-receipt", SHA256: "fixture"}}, 1200, 24, 2, now)
	if report.Base.Records != 6 || report.Base.Questions.Exceeded != 5 || report.Base.Answers.Exceeded != 5 || report.WindowSnapshot.Records != 2 || report.ByOrigin["unknown"].Records != 5 || report.ByOrigin["human"].Records != 0 {
		t.Fatalf("%+v", report)
	}
	for _, r := range report.Reviews {
		if r.TailOnlyConstraint != "pending_verification" || r.SubsequentTaskImpact != "pending_verification" || !strings.Contains(r.Tail, "预算") && r.RunID == "a" {
			t.Fatal(r)
		}
		if len([]rune(r.RetainedHead)) > 120 || len([]rune(r.RetainedEnd)) > 120 {
			t.Fatal(r)
		}
	}
	normalized := memorytext.Normalize(records[0].Query)
	r := report.Reviews[0]
	if r.CandidateHash != Digest([]byte(memorytext.Truncate(normalized, 400))) {
		t.Fatal("live truncation drift")
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), strings.Repeat("需", 400)) {
		t.Fatal("full conversation exported")
	}
}
func TestNearestRankAndTrimUnicode(t *testing.T) {
	s := Summarize([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 5)
	if s.P50 != 5 || s.P90 != 9 || s.P95 != 10 || s.Max != 10 || s.ExceededRatio != .5 {
		t.Fatal(s)
	}
	if memorytext.Truncate(" \n中😀文\t", 2) != "中😀..." {
		t.Fatal("not same rune/trim contract")
	}
}
func TestProvenanceRequiresExactReceipts(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "run_fixture")
	attempt := filepath.Join(run, "attempts", "case")
	os.MkdirAll(attempt, 0700)
	os.WriteFile(filepath.Join(attempt, "result.json"), []byte(`{"run_id":"actual","analysis":{},"files":{"trace":"trace.json"}}`), 0600)
	e, err := EvaluationEvidence(root)
	if err != nil || len(e) != 0 {
		t.Fatal(e, err)
	}
	os.WriteFile(filepath.Join(run, "summary.json"), []byte(`{"metric_method":"fixture","attempt_count":1}`), 0600)
	e, err = EvaluationEvidence(root)
	if err != nil || len(e) != 1 || e["actual"].Origin != "evaluation" || e["actual"].SHA256 == "" {
		t.Fatal(e, err)
	}
	proof := filepath.Join(root, "human-proof.json")
	os.WriteFile(proof, []byte(`{"run_id":"human-run","origin":"human","reason":"explicit local operator provenance attestation"}`), 0600)
	manifest := filepath.Join(root, "manifest.json")
	b, _ := json.Marshal([]map[string]string{{"run_id": "human-run", "origin": "human", "path": proof}})
	os.WriteFile(manifest, b, 0600)
	if err = AddAttestations(e, manifest); err != nil || e["human-run"].Origin != "human" {
		t.Fatal(e, err)
	}
}
func TestAuditRedactionBeforeSnippetBoundary(t *testing.T) {
	now := time.Now()
	text := strings.Repeat("x", 1190) + " api_key=" + strings.Repeat("s", 50)
	report := Build([]Record{{RunID: "fixture", Answer: text, CreatedAt: now}}, nil, 1200, 24, 5, now)
	if len(report.Reviews) != 1 {
		t.Fatal(report)
	}
	r := report.Reviews[0]
	if strings.Contains(r.Tail, "ssss") || strings.Contains(r.RetainedEnd, "ssss") || r.Length != 1249 || r.DiscardedLength != 49 {
		t.Fatal(r)
	}
}
