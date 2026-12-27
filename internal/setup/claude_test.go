package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func claudeFile(dir string) string { return filepath.Join(dir, ".claude", "settings.local.json") }

func writeClaude(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeFile(dir), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readAllow(t *testing.T, dir string) (map[string]any, []any) {
	t.Helper()
	b, err := os.ReadFile(claudeFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not json: %s", b)
	}
	allow, _ := m["permissions"].(map[string]any)["allow"].([]any)
	return m, allow
}

func TestAllowCreatesFile(t *testing.T) {
	dir := t.TempDir()
	changed, err := AllowClaudeTools(dir)
	if err != nil || !changed {
		t.Fatalf("AllowClaudeTools = %v, %v", changed, err)
	}
	if _, allow := readAllow(t, dir); len(allow) != 1 || allow[0] != ClaudeToolPermission {
		t.Fatalf("allow = %v", allow)
	}
}

func TestAllowMergesAndPreserves(t *testing.T) {
	dir := t.TempDir()
	writeClaude(t, dir, `{"env":{"FOO":"bar"},"permissions":{"allow":["Bash(go test:*)"],"deny":["Read(./.env)"]},"model":"x"}`)
	if changed, err := AllowClaudeTools(dir); err != nil || !changed {
		t.Fatalf("AllowClaudeTools = %v, %v", changed, err)
	}
	m, allow := readAllow(t, dir)
	if len(allow) != 2 || allow[0] != "Bash(go test:*)" || allow[1] != ClaudeToolPermission {
		t.Fatalf("allow = %v", allow)
	}
	if m["env"].(map[string]any)["FOO"] != "bar" || m["model"] != "x" || m["permissions"].(map[string]any)["deny"].([]any)[0] != "Read(./.env)" {
		t.Fatalf("other keys lost: %v", m)
	}
	if changed, err := AllowClaudeTools(dir); err != nil || changed {
		t.Fatalf("second call = %v, %v; want no change", changed, err)
	}
	if _, allow := readAllow(t, dir); len(allow) != 2 {
		t.Fatalf("entry duplicated: %v", allow)
	}
}

func TestAllowInvalidJSONUntouched(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	writeClaude(t, dir, `{not json`)
	if _, err := AllowClaudeTools(dir); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if b, _ := os.ReadFile(claudeFile(dir)); string(b) != `{not json` {
		t.Fatalf("file changed: %q", b)
	}
	r := w.local(Options{Dir: dir, Agent: "claude"})
	if !strings.Contains(strings.Join(r.Notes, "\n"), "could not update") {
		t.Fatalf("notes = %q", r.Notes)
	}
	if b, _ := os.ReadFile(claudeFile(dir)); string(b) != `{not json` {
		t.Fatalf("file changed by setup: %q", b)
	}
}

func TestAllowWrongShapeUntouched(t *testing.T) {
	dir := t.TempDir()
	writeClaude(t, dir, `{"permissions":{"allow":"everything"}}`)
	if _, err := AllowClaudeTools(dir); err == nil {
		t.Fatal("string allow accepted")
	}
	if b, _ := os.ReadFile(claudeFile(dir)); string(b) != `{"permissions":{"allow":"everything"}}` {
		t.Fatalf("file changed: %q", b)
	}
}

func TestClaudeAgentAllowsTools(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	r := w.local(Options{Dir: dir, Agent: "claude"})
	if !strings.Contains(strings.Join(r.Notes, "\n"), "allowed handoff's tools in .claude/settings.local.json") {
		t.Fatalf("notes = %q", r.Notes)
	}
	if _, allow := readAllow(t, dir); len(allow) != 1 {
		t.Fatalf("allow = %v", allow)
	}
}

func TestNoAgentNoWrite(t *testing.T) {
	w := newWorld(t)
	dir := w.repo("api")
	w.local(Options{Dir: dir})
	if _, err := os.Stat(filepath.Join(dir, ".claude")); !os.IsNotExist(err) {
		t.Fatal(".claude created without -agent claude")
	}
}
