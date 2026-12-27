package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dsandor/handoff/internal/config"
)

// ClaudeToolPermission allows every tool of the handoff plugin's MCP server
// in Claude Code, and nothing else.
const ClaudeToolPermission = "mcp__plugin_handoff_handoff"

// AllowClaudeTools adds ClaudeToolPermission to permissions.allow in the
// project's .claude/settings.local.json, leaving every other setting alone.
// A file that is not the expected shape is left untouched and reported.
func AllowClaudeTools(projectDir string) (changed bool, err error) {
	path := filepath.Join(projectDir, ".claude", "settings.local.json")
	top := map[string]json.RawMessage{}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return false, err
	case len(bytes.TrimSpace(b)) > 0:
		if err := json.Unmarshal(b, &top); err != nil {
			return false, fmt.Errorf("it is not valid JSON (%v)", err)
		}
	}
	perms := map[string]json.RawMessage{}
	if raw, ok := top["permissions"]; ok {
		if err := json.Unmarshal(raw, &perms); err != nil {
			return false, errors.New(`"permissions" is not an object`)
		}
	}
	var allow []json.RawMessage
	if raw, ok := perms["allow"]; ok {
		if err := json.Unmarshal(raw, &allow); err != nil {
			return false, errors.New(`"permissions.allow" is not a list`)
		}
	}
	for _, item := range allow {
		var s string
		if json.Unmarshal(item, &s) == nil && s == ClaudeToolPermission {
			return false, nil
		}
	}
	entry, _ := json.Marshal(ClaudeToolPermission)
	perms["allow"], _ = json.Marshal(append(allow, entry))
	top["permissions"], _ = json.Marshal(perms)
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, config.WriteFileAtomic(path, append(out, '\n'), 0o600)
}

// allowClaude runs AllowClaudeTools and turns the outcome into summary notes.
// A failure here never fails setup.
func allowClaude(projectDir string) []string {
	changed, err := AllowClaudeTools(projectDir)
	switch {
	case err != nil:
		return []string{fmt.Sprintf("could not update .claude/settings.local.json: %v; add %q to permissions.allow yourself", err, ClaudeToolPermission)}
	case changed:
		return []string{"allowed handoff's tools in .claude/settings.local.json"}
	}
	return nil
}
