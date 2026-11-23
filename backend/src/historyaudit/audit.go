// Package historyaudit builds aggregate reports without exporting conversations.
package historyaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/memorytext"
)

type Record struct {
	RunID, AccountID, SessionID, Query, Answer string
	CreatedAt                                  time.Time
}
type Evidence struct {
	Origin string `json:"origin"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type Stats struct {
	Samples       int     `json:"samples"`
	Threshold     int     `json:"threshold"`
	Exceeded      int     `json:"exceeded"`
	ExceededRatio float64 `json:"exceeded_ratio"`
	P50           int     `json:"p50"`
	P90           int     `json:"p90"`
	P95           int     `json:"p95"`
	Max           int     `json:"max"`
}
type Group struct {
	Records   int   `json:"records"`
	Questions Stats `json:"questions"`
	Answers   Stats `json:"answers"`
}
type Review struct {
	RunID                string    `json:"run_id"`
	Field                string    `json:"field"`
	Origin               string    `json:"origin"`
	Evidence             *Evidence `json:"evidence,omitempty"`
	Length               int       `json:"length"`
	RetainedLength       int       `json:"retained_length"`
	DiscardedLength      int       `json:"discarded_length"`
	RetainedHead         string    `json:"retained_head_excerpt"`
	RetainedEnd          string    `json:"retained_end_excerpt"`
	Tail                 string    `json:"discarded_tail_excerpt"`
	TailExcerptTruncated bool      `json:"tail_excerpt_truncated"`
	CandidateHash        string    `json:"candidate_text_sha256"`
	TailOnlyConstraint   string    `json:"tail_only_constraint"`
	SubsequentTaskImpact string    `json:"subsequent_task_impact"`
	SampleType           string    `json:"sample_type"`
}
type Report struct {
	ConfigValues     map[string]string   `json:"config_values"`
	ConfigKeySources map[string]string   `json:"config_key_sources"`
	ConfigFallbacks  []string            `json:"config_fallbacks"`
	DatasetHash      string              `json:"dataset_sha256"`
	OriginEvidence   map[string]Evidence `json:"origin_evidence"`
	Version          string              `json:"version"`
	GeneratedAt      time.Time           `json:"generated_at"`
	AsOf             time.Time           `json:"as_of"`
	ConfigSource     string              `json:"config_source"`
	ConfigHash       string              `json:"config_sha256"`
	MaxTurnChars     int                 `json:"max_turn_chars"`
	WindowHours      int                 `json:"window_hours"`
	WindowTurns      int                 `json:"window_turns"`
	TextMethod       string              `json:"text_method"`
	PercentileMethod string              `json:"percentile_method"`
	Scope            string              `json:"scope"`
	Base             Group               `json:"base_eligible"`
	ByOrigin         map[string]Group    `json:"by_origin"`
	WindowSnapshot   Group               `json:"window_snapshot"`
	Reviews          []Review            `json:"overlong_reviews"`
	Notes            []string            `json:"notes"`
}

func Digest(b []byte) string { h := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(h[:]) }
func Summarize(values []int, threshold int) Stats {
	s := Stats{Samples: len(values), Threshold: threshold}
	if len(values) == 0 {
		return s
	}
	v := append([]int(nil), values...)
	sort.Ints(v)
	for _, n := range v {
		if n > threshold {
			s.Exceeded++
		}
	}
	s.ExceededRatio = float64(s.Exceeded) / float64(s.Samples)
	percentile := func(p float64) int { return v[int(math.Ceil(p*float64(len(v))))-1] }
	s.P50 = percentile(.5)
	s.P90 = percentile(.9)
	s.P95 = percentile(.95)
	s.Max = v[len(v)-1]
	return s
}
func summarize(records []Record, max int) Group {
	q, a := []int{}, []int{}
	for _, r := range records {
		q = append(q, len([]rune(memorytext.Normalize(r.Query))))
		a = append(a, len([]rune(memorytext.Normalize(r.Answer))))
	}
	return Group{len(records), Summarize(q, max/3), Summarize(a, max)}
}

var secretPattern = regexp.MustCompile(`(?i)(authorization:\s*bearer\s+|api[_-]?key["']?\s*[:=]\s*["']?|token["']?\s*[:=]\s*["']?|password["']?\s*[:=]\s*["']?)[^"',\s]+`)

// Same secret prefixes as agent.redactTraceText; mask before taking snippets.
// Length-preserving masks prevent a snippet boundary from exposing a secret value.
func redact(s string) string {
	return secretPattern.ReplaceAllStringFunc(s, func(match string) string {
		indexes := secretPattern.FindStringSubmatchIndex(match)
		prefix := match[indexes[2]:indexes[3]]
		return prefix + strings.Repeat("*", len([]rune(match[len(prefix):])))
	})
}
func clip(r []rune, n int) string {
	if len(r) > n {
		return string(r[:n])
	}
	return string(r)
}
func Build(records []Record, evidence map[string]Evidence, max, hours, turns int, asOf time.Time) Report {
	if max <= 0 {
		max = memorytext.DefaultMaxTurnChars
	}
	if hours <= 0 {
		hours = 24
	}
	if turns <= 0 {
		turns = 5
	}
	if turns > 20 {
		turns = 5
	} // live store limit normalization
	report := Report{Version: "history-audit.v1", GeneratedAt: time.Now().UTC(), AsOf: asOf, MaxTurnChars: max, WindowHours: hours, WindowTurns: turns, TextMethod: "strings.TrimSpace -> Unicode runes; prefix limit + literal ... (shared memorytext.Truncate)", PercentileMethod: "nearest rank ceil(p*N); empty set returns zero lengths (samples=0)", Scope: "all completed/nonempty runs joined to same-account user message and undeleted same-account session; base is NOT the moving 24h/5-turn sample", Base: summarize(records, max), ByOrigin: map[string]Group{}, Reviews: []Review{}, Notes: []string{"No account-name inference. Unknown is not human.", "Window snapshot: most recent configured turns per account/session in [as_of-window,as_of], ordered by created_at DESC, run_id DESC.", "Snippets only for overlong fields, never full conversations. Candidate hash is of the exact truncated model candidate including ellipsis.", "Tail-only constraints and downstream impact require source review and follow-up task evidence; no semantic model is called."}}
	groups := map[string][]Record{"human": {}, "evaluation": {}, "unknown": {}}
	sessions := map[string][]Record{}
	sort.Slice(records, func(i, j int) bool {
		if records[i].CreatedAt.Equal(records[j].CreatedAt) {
			return records[i].RunID > records[j].RunID
		}
		return records[i].CreatedAt.After(records[j].CreatedAt)
	})
	snapshot := []Record{}
	report.OriginEvidence = map[string]Evidence{}
	var fingerprint strings.Builder
	for _, r := range records {
		fingerprint.WriteString(Digest([]byte(r.RunID + "\x00" + r.AccountID + "\x00" + r.SessionID + "\x00" + r.CreatedAt.Format(time.RFC3339Nano) + "\x00" + r.Query + "\x00" + r.Answer)))
		origin := "unknown"
		ev, known := evidence[r.RunID]
		if known && (ev.Origin == "evaluation" || ev.Origin == "human") {
			origin = ev.Origin
		}
		groups[origin] = append(groups[origin], r)
		if origin != "unknown" {
			report.OriginEvidence[r.RunID] = ev
		}
		key := r.AccountID + "\x00" + r.SessionID
		if !r.CreatedAt.Before(asOf.Add(-time.Duration(hours)*time.Hour)) && !r.CreatedAt.After(asOf) && len(sessions[key]) < turns {
			sessions[key] = append(sessions[key], r)
			snapshot = append(snapshot, r)
		}
		for _, field := range []struct {
			name, text string
			limit      int
		}{{"question", r.Query, max / 3}, {"answer", r.Answer, max}} {
			normalized := []rune(memorytext.Normalize(field.text))
			if len(normalized) <= field.limit {
				continue
			}
			safe := []rune(redact(string(normalized)))
			kept, tail := safe[:field.limit], safe[field.limit:]
			end := kept
			if len(end) > 120 {
				end = end[len(end)-120:]
			}
			review := Review{RunID: r.RunID, Field: field.name, Origin: origin, Length: len(normalized), RetainedLength: len(kept), DiscardedLength: len(tail), RetainedHead: clip(kept, 120), RetainedEnd: clip(end, 120), Tail: clip(tail, 240), TailExcerptTruncated: len(tail) > 240, CandidateHash: Digest([]byte(memorytext.Truncate(field.text, field.limit))), TailOnlyConstraint: "pending_verification", SubsequentTaskImpact: "pending_verification", SampleType: "real_persisted_record_not_proven_user_failure"}
			if known {
				copy := ev
				review.Evidence = &copy
			}
			report.Reviews = append(report.Reviews, review)
		}
	}
	for origin, rs := range groups {
		report.ByOrigin[origin] = summarize(rs, max)
	}
	report.DatasetHash = Digest([]byte(fingerprint.String()))
	report.WindowSnapshot = summarize(snapshot, max)
	return report
}

// EvaluationEvidence only trusts exact run IDs in evaluator attempt receipts AND
// an evaluator summary in the same run directory. It never classifies by username.
// Setup turns lacking an explicit receipt remain unknown.
func EvaluationEvidence(root string) (map[string]Evidence, error) {
	out := map[string]Evidence{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "result.json" {
			return nil
		}
		dir := filepath.Dir(path)
		attempts := filepath.Dir(dir)
		run := filepath.Dir(attempts)
		if filepath.Base(attempts) != "attempts" || !strings.HasPrefix(filepath.Base(run), "run_") {
			return nil
		}
		summary, err := os.ReadFile(filepath.Join(run, "summary.json"))
		if err != nil {
			return nil
		}
		var s map[string]json.RawMessage
		if json.Unmarshal(summary, &s) != nil || s["metric_method"] == nil || s["attempt_count"] == nil {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var receipt struct {
			RunID    string            `json:"run_id"`
			Analysis json.RawMessage   `json:"analysis"`
			Files    map[string]string `json:"files"`
		}
		if json.Unmarshal(raw, &receipt) != nil || receipt.RunID == "" || receipt.Analysis == nil || receipt.Files["trace"] == "" {
			return nil
		}
		// Hash both proof artifacts so a rerun can detect receipt changes.
		out[receipt.RunID] = Evidence{Origin: "evaluation", Path: filepath.ToSlash(path) + " + " + filepath.ToSlash(filepath.Join(run, "summary.json")), SHA256: Digest(append(append([]byte(nil), raw...), summary...))}
		return nil
	})
	return out, err
}

// Attestations are explicit provenance records, not guessed labels. Local JSON
// proof must itself carry the same run_id and origin; report keeps its hash.
func AddAttestations(out map[string]Evidence, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var refs []struct {
		RunID  string `json:"run_id"`
		Origin string `json:"origin"`
		Path   string `json:"path"`
	}
	if err = json.Unmarshal(raw, &refs); err != nil {
		return err
	}
	for _, ref := range refs {
		b, err := os.ReadFile(ref.Path)
		if err != nil {
			return err
		}
		var proof struct {
			RunID  string `json:"run_id"`
			Origin string `json:"origin"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(b, &proof) != nil || proof.RunID != ref.RunID || proof.Origin != ref.Origin || proof.Reason == "" || (ref.Origin != "human" && ref.Origin != "evaluation") {
			return fmt.Errorf("invalid provenance attestation")
		}
		if prior, ok := out[ref.RunID]; ok && prior.Origin != ref.Origin {
			return fmt.Errorf("conflicting provenance")
		}
		out[ref.RunID] = Evidence{ref.Origin, ref.Path, Digest(b)}
	}
	return nil
}
