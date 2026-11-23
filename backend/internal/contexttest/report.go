// Package contexttest writes opt-in test evidence. Production imports none of it.
package contexttest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Write(t *testing.T, value any) {
	t.Helper()
	dir := os.Getenv("SHOPAGENT_CONTEXT_TEST_REPORT_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	name := strings.NewReplacer("/", "-", " ", "_").Replace(t.Name()) + ".json"
	if err = os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
