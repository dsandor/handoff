// Package config reads and writes a project's handoff settings.
//
// Settings live in <project>/.handoff/config.json. The HANDOFF_URL,
// HANDOFF_TOKEN and HANDOFF_PEER environment variables, when set, win over
// the file, so setups that predate the file keep working.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Config is one project's connection to a handoff server.
type Config struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Name  string `json:"name,omitempty"`
	Peer  string `json:"peer,omitempty"`
	// Local means the server is the one this machine runs for itself; it is
	// started on demand and its address comes from the machine-wide state.
	Local bool `json:"local,omitempty"`
}

// ErrNotSetUp is returned when neither the file nor the environment gives a
// URL and a token.
var ErrNotSetUp = errors.New("handoff is not set up for this project; run /handoff:setup (or `handoff setup`)")

// Path is the settings file for a project directory.
func Path(dir string) string {
	return filepath.Join(dir, ".handoff", "config.json")
}

// Find returns dir, or its nearest parent, that holds a settings file.
func Find(dir string) (string, bool) {
	d, err := filepath.Abs(dir)
	if err != nil {
		d = dir
	}
	for {
		if fi, err := os.Stat(Path(d)); err == nil && !fi.IsDir() {
			return d, true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
}

// Load reads the settings file in dir. It does not look at parents or the
// environment.
func Load(dir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(Path(dir))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(Path(dir) + ": " + err.Error())
	}
	return c, nil
}

// Save writes the settings file with mode 0600 and keeps .handoff/ out of git.
func Save(dir string, c Config) error {
	hd := filepath.Join(dir, ".handoff")
	if err := os.MkdirAll(hd, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(hd, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(Path(dir), append(b, '\n'), 0o600)
}

// WriteFileAtomic writes via a temp file in the same directory and a rename.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, mode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// Resolve returns the settings in effect for dir: the file in dir or its
// nearest parent, overlaid with the environment. overridden names the
// environment variables that replaced a different value from the file.
func Resolve(dir string) (c Config, projectDir string, overridden []string, err error) {
	projectDir = dir
	if pd, ok := Find(dir); ok {
		projectDir = pd
		if c, err = Load(pd); err != nil {
			return c, projectDir, nil, err
		}
	}
	overlay := func(env string, field *string) bool {
		v := os.Getenv(env)
		// "${...}" is a placeholder an MCP config passed through unexpanded
		// because the variable was unset; it is not a value.
		if v == "" || v == *field || strings.HasPrefix(v, "${") {
			return false
		}
		if *field != "" {
			overridden = append(overridden, env)
		}
		*field = v
		return true
	}
	if overlay("HANDOFF_URL", &c.URL) {
		c.Local = false
	}
	overlay("HANDOFF_TOKEN", &c.Token)
	overlay("HANDOFF_PEER", &c.Peer)
	if c.URL == "" || c.Token == "" {
		return c, projectDir, overridden, ErrNotSetUp
	}
	return c, projectDir, overridden, nil
}

// Home is the machine-wide state directory: HANDOFF_HOME, else handoff/
// under the user's config directory.
func Home() (string, error) {
	if h := os.Getenv("HANDOFF_HOME"); h != "" {
		return h, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "handoff"), nil
}
