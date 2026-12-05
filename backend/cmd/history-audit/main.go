// history-audit never uses store.OpenMySQL (which can migrate/seed). The only
// SQL access is SELECT inside a repeatable-read READ ONLY transaction.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/historyaudit"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	_ "github.com/go-sql-driver/mysql"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "history-audit failed:", err)
		os.Exit(1)
	}
}
func run() error {
	out := flag.String("out", "", "JSON report path (0600); otherwise stdout")
	evalRoot := flag.String("eval-root", "", "local evaluator artifacts root; exact run-ID receipts only")
	attest := flag.String("provenance", "", "optional explicit provenance attestations manifest")
	configFile := flag.String("config-json", "", "read-only configcenter snapshot file")
	configURL := flag.String("config-url", "", "read-only configcenter GET URL (never printed; no fallback on failure)")
	asOfRaw := flag.String("as-of", "", "RFC3339 timestamp; defaults to now")
	sampleType := flag.String("sample-type", "real_persisted", "real_persisted or synthetic (fixture input only)")
	fixture := flag.String("fixture", "", "offline JSON []Record input, never a database connection")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if *configFile != "" && *configURL != "" {
		return fmt.Errorf("choose config-json or config-url")
	}
	values := map[string]string{}
	keySources := map[string]string{}
	for _, c := range configcenter.DefaultConfigs("") {
		values[c.ConfigKey] = c.ConfigValue
		keySources[c.ConfigKey] = "source_defaults:backend/src/configcenter/center.go"
	}
	source := "source_defaults: backend/src/configcenter/center.go (NOT verified running configuration)"
	if *configFile != "" || *configURL != "" {
		var raw []byte
		var err error
		if *configFile != "" {
			raw, err = os.ReadFile(*configFile)
			source = "config_snapshot_file:" + *configFile
		} else {
			req, e := http.NewRequestWithContext(ctx, http.MethodGet, *configURL, nil)
			if e != nil {
				return fmt.Errorf("invalid config URL")
			}
			client := &http.Client{Timeout: 5 * time.Second}
			resp, e := client.Do(req)
			if e != nil {
				return fmt.Errorf("config GET unavailable (no fallback)")
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				return fmt.Errorf("config GET HTTP %d", resp.StatusCode)
			}
			raw, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			source = "configcenter_GET_snapshot:" + historyaudit.Digest([]byte(*configURL))
		}
		if err != nil {
			return fmt.Errorf("config snapshot unavailable")
		}
		var doc struct {
			Configs []struct {
				Key   string `json:"config_key"`
				Value string `json:"config_value"`
			} `json:"configs"`
		}
		if json.Unmarshal(raw, &doc) != nil || len(doc.Configs) == 0 {
			return fmt.Errorf("invalid configcenter snapshot")
		}
		for _, c := range doc.Configs {
			values[c.Key] = c.Value
			keySources[c.Key] = source
		}
	}
	fallbacks := []string{}
	num := func(key string, fallback int) int {
		v, e := strconv.Atoi(values[key])
		if e != nil || v <= 0 {
			fallbacks = append(fallbacks, key+":invalid_or_nonpositive_uses_default")
			return fallback
		}
		return v
	}
	max, hours, turns := num("memory.max_turn_chars", 1200), num("memory.window_hours", 24), num("memory.window_turns", 5)
	asOf := time.Now().UTC()
	if *asOfRaw != "" {
		v, e := time.Parse(time.RFC3339, *asOfRaw)
		if e != nil {
			return fmt.Errorf("invalid as-of timestamp")
		}
		asOf = v
	}
	evidence := map[string]historyaudit.Evidence{}
	if *evalRoot != "" {
		var e error
		evidence, e = historyaudit.EvaluationEvidence(*evalRoot)
		if e != nil {
			return fmt.Errorf("evaluation evidence unreadable")
		}
	}
	if *attest != "" {
		if e := historyaudit.AddAttestations(evidence, *attest); e != nil {
			return fmt.Errorf("provenance verification failed")
		}
	}
	var records []historyaudit.Record
	if *fixture != "" {
		if *sampleType != "synthetic" {
			return fmt.Errorf("fixture requires -sample-type synthetic")
		}
		raw, e := os.ReadFile(*fixture)
		if e != nil {
			return fmt.Errorf("fixture unavailable")
		}
		if json.Unmarshal(raw, &records) != nil {
			return fmt.Errorf("invalid fixture")
		}
	} else {
		if *sampleType != "real_persisted" {
			return fmt.Errorf("database reports must be real_persisted")
		}
		dsn := os.Getenv("MYSQL_DSN")
		if dsn == "" {
			return fmt.Errorf("explicit MYSQL_DSN required")
		}
		db, e := sql.Open("mysql", dsn)
		if e != nil {
			return fmt.Errorf("invalid database connection configuration")
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		tx, e := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if e != nil {
			return fmt.Errorf("read-only database transaction unavailable")
		}
		defer tx.Rollback()
		rows, e := tx.QueryContext(ctx, `SELECT ar.run_id,ar.account_id,ar.session_id,um.content,COALESCE(ar.content,''),ar.created_at `+store.ConversationHistoryEligibilitySQL+` ORDER BY ar.created_at DESC,ar.run_id DESC`)
		if e != nil {
			return fmt.Errorf("history SELECT failed")
		}
		for rows.Next() {
			var r historyaudit.Record
			if e := rows.Scan(&r.RunID, &r.AccountID, &r.SessionID, &r.Query, &r.Answer, &r.CreatedAt); e != nil {
				rows.Close()
				return fmt.Errorf("history row decode failed (parseTime=true required)")
			}
			records = append(records, r)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return fmt.Errorf("history row iteration failed")
		}
	}
	report := historyaudit.Build(records, evidence, max, hours, turns, asOf)
	report.ConfigSource = source
	if turns > 20 {
		fallbacks = append(fallbacks, "memory.window_turns:store_limit_gt20_uses_5")
	}
	report.ConfigFallbacks = fallbacks
	report.ConfigValues = map[string]string{}
	report.ConfigKeySources = map[string]string{}
	selected := map[string]string{}
	for _, k := range []string{"memory.max_turn_chars", "memory.window_hours", "memory.window_turns", "memory.enabled"} {
		selected[k] = values[k]
		report.ConfigValues[k] = values[k]
		report.ConfigKeySources[k] = keySources[k]
	}
	b, _ := json.Marshal(selected)
	report.ConfigHash = historyaudit.Digest(b)
	if *sampleType == "synthetic" {
		report.Scope = "SYNTHETIC offline fixture; not real user distribution"
		for i := range report.Reviews {
			report.Reviews[i].SampleType = "synthetic"
		}
	}
	raw, e := json.MarshalIndent(report, "", "  ")
	if e != nil {
		return e
	}
	raw = append(raw, '\n')
	if *out != "" {
		f, e := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if e != nil {
			return fmt.Errorf("report file unavailable")
		}
		defer f.Close()
		if e = f.Chmod(0600); e != nil {
			return e
		}
		_, e = f.Write(raw)
		return e
	}
	_, e = os.Stdout.Write(raw)
	return e
}
