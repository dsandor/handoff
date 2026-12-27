// Package localserver manages the handoff server a machine runs for itself:
// its state directory, its tokens, and starting it on demand so nobody has to
// keep a terminal open.
package localserver

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/server"
)

// FirstPort is where the search for a free port starts.
const FirstPort = 8787

// beforeStart runs just before the server process is started. Tests use it.
var beforeStart = func(port int) {}

// Executable locates the handoff binary to start as the server. Tests
// replace it.
var Executable = os.Executable

// State describes the local server. It lives in <home>/server.json.
type State struct {
	Port      int    `json:"port"`
	Listen    string `json:"listen"`               // "127.0.0.1", or "" for all interfaces
	PublicURL string `json:"public_url,omitempty"` // address other machines use; set by `handoff invite -url`
	PID       int    `json:"pid,omitempty"`
	Instance  string `json:"instance"` // random id the server reports; not a secret
}

// URL is the address local clients use.
func (s State) URL() string { return "http://127.0.0.1:" + strconv.Itoa(s.Port) }

func statePath(home string) string  { return filepath.Join(home, "server.json") }
func agentsPath(home string) string { return filepath.Join(home, "agents.json") }

// TokensPath is the local server's tokens file.
func TokensPath(home string) string { return filepath.Join(home, "tokens.txt") }

// LoadState reads the server state; os.ErrNotExist before first setup.
func LoadState(home string) (State, error) {
	var s State
	b, err := os.ReadFile(statePath(home))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s: %w", statePath(home), err)
	}
	return s, nil
}

// SaveState writes the server state.
func SaveState(home string, s State) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return config.WriteFileAtomic(statePath(home), append(b, '\n'), 0o600)
}

// lock takes an exclusive lock for changes to the state directory.
func lock(home string) (func(), error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(home, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func parseTokens(b []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if name, tok, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(name)] = strings.TrimSpace(tok)
		}
	}
	return out
}

// LookupToken returns the token for name in a tokens file.
func LookupToken(tokensFile, name string) (string, bool) {
	b, err := os.ReadFile(tokensFile)
	if err != nil {
		return "", false
	}
	tok, ok := parseTokens(b)[name]
	return tok, ok && tok != ""
}

// AddToken returns name's token, appending a new name=token line if the name
// is not in the file yet. The file is locked while it is read and extended.
func AddToken(tokensFile, name string) (token string, created bool, err error) {
	if name == "" || strings.ContainsAny(name, "=#\n\r\t ") {
		return "", false, fmt.Errorf("bad agent name %q", name)
	}
	f, err := os.OpenFile(tokensFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return "", false, err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	b, err := io.ReadAll(f)
	if err != nil {
		return "", false, err
	}
	if tok := parseTokens(b)[name]; tok != "" {
		return tok, false, nil
	}
	if token, err = NewToken(); err != nil {
		return "", false, err
	}
	line := name + "=" + token + "\n"
	if len(b) > 0 && b[len(b)-1] != '\n' {
		line = "\n" + line
	}
	if _, err := f.Write([]byte(line)); err != nil {
		return "", false, err
	}
	return token, true, f.Sync()
}

// NewToken returns a fresh random token.
func NewToken() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// InitTokens creates the tokens file with one operator token ("human") if
// the file does not exist. A file that is already there, even an empty one,
// is left as it is.
func InitTokens(tokensFile string) (created bool, err error) {
	f, err := os.OpenFile(tokensFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	token, err := NewToken()
	if err != nil {
		return false, err
	}
	if _, err := f.Write([]byte("human=" + token + "\n")); err != nil {
		return false, err
	}
	return true, f.Sync()
}

// RotateToken gives name a new token, replacing its line, or adding one if
// the name is not in the file, and returns the token.
func RotateToken(tokensFile, name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "=#\n\r\t ") {
		return "", fmt.Errorf("bad agent name %q", name)
	}
	f, err := os.OpenFile(tokensFile, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	token, err := NewToken()
	if err != nil {
		return "", err
	}
	var lines []string
	done := false
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if !tokenLineFor(line, name) {
			lines = append(lines, line)
			continue
		}
		if !done {
			done = true
			lines = append(lines, name+"="+token+"\n")
		}
	}
	if !done {
		if len(b) > 0 && b[len(b)-1] != '\n' {
			lines = append(lines, "\n")
		}
		lines = append(lines, name+"="+token+"\n")
	}
	out := []byte(strings.Join(lines, ""))
	if _, err := f.WriteAt(out, 0); err != nil {
		return "", err
	}
	if err := f.Truncate(int64(len(out))); err != nil {
		return "", err
	}
	return token, f.Sync()
}

// tokenLineFor reports whether line is the name=token entry for name.
func tokenLineFor(line, name string) bool {
	t := strings.TrimSpace(line)
	n, _, ok := strings.Cut(t, "=")
	return ok && !strings.HasPrefix(t, "#") && strings.TrimSpace(n) == name
}

var (
	// ErrLastToken is returned when removing a name would leave the tokens
	// file with no agents, which the server refuses to load.
	ErrLastToken = errors.New("that is the only name in the tokens file; the server needs at least one")
	// ErrNoSuchName is returned when the name is not in the tokens file.
	ErrNoSuchName = errors.New("no such name in the tokens file")
)

// RemoveToken deletes name's line from the tokens file and keeps every other
// line as it was. The file is locked while it is rewritten, like AddToken.
func RemoveToken(tokensFile, name string) error {
	f, err := os.OpenFile(tokensFile, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	all := parseTokens(b)
	if all[name] == "" {
		return ErrNoSuchName
	}
	usable := 0
	for _, tok := range all {
		if tok != "" {
			usable++
		}
	}
	if usable == 1 {
		return ErrLastToken
	}
	var keep []string
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if tokenLineFor(line, name) {
			continue
		}
		keep = append(keep, line)
	}
	out := []byte(strings.Join(keep, ""))
	if _, err := f.WriteAt(out, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(out))); err != nil {
		return err
	}
	return f.Sync()
}

// Agents maps each local agent name to its project directory.
func Agents(home string) (map[string]string, error) {
	out := map[string]string{}
	b, err := os.ReadFile(agentsPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", agentsPath(home), err)
	}
	return out, nil
}

// SetAgent records which project directory an agent name belongs to.
func SetAgent(home, name, projectDir string) error {
	unlock, err := lock(home)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := Agents(home)
	if err != nil {
		return err
	}
	for other, dir := range m {
		if dir == projectDir && other != name {
			delete(m, other) // the project was set up again under a new name
		}
	}
	m[name] = projectDir
	b, _ := json.MarshalIndent(m, "", "  ")
	return config.WriteFileAtomic(agentsPath(home), append(b, '\n'), 0o600)
}

// portFree reports whether nothing listens on port, on any interface.
func portFree(port int) bool {
	for _, addr := range []string{":" + strconv.Itoa(port), "127.0.0.1:" + strconv.Itoa(port)} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		l.Close()
	}
	return true
}

func freePort(from int) (int, error) {
	for p := from; p < from+200 && p < 65536; p++ {
		if portFree(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port between %d and %d", from, from+199)
}

// Init creates the state directory, a port, an instance id and the human
// token on first use, and returns the existing state after that.
func Init(home string) (State, error) {
	unlock, err := lock(home)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	if s, err := LoadState(home); err == nil {
		return s, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return State{}, err
	}
	port, err := freePort(FirstPort)
	if err != nil {
		return State{}, err
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return State{}, err
	}
	s := State{Port: port, Listen: "127.0.0.1", Instance: hex.EncodeToString(raw)}
	if _, _, err := AddToken(TokensPath(home), "human"); err != nil {
		return State{}, err
	}
	if _, err := instanceKey(home); err != nil {
		return State{}, err
	}
	return s, SaveState(home, s)
}

var probe = &http.Client{Timeout: 2 * time.Second}

// KeyPath is the file holding the key the local server proves itself with.
func KeyPath(home string) string { return filepath.Join(home, "instance.key") }

// instanceKey returns the key, creating it (mode 0600) if it does not exist.
func instanceKey(home string) ([]byte, error) {
	if b, err := os.ReadFile(KeyPath(home)); err == nil && len(b) >= 32 {
		return b, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	key := []byte(hex.EncodeToString(raw))
	if err := config.WriteFileAtomic(KeyPath(home), key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

// Ours reports whether the program answering on the state's port is this
// machine's handoff server. It sends no token. The server has to prove it
// holds the key in the state directory for a fresh nonce, so a program that
// only learned the instance id cannot pass.
func Ours(home string, s State) bool {
	if s.Instance == "" {
		return false
	}
	key, err := os.ReadFile(KeyPath(home))
	if err != nil || len(key) < 32 {
		return false
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return false
	}
	nonce := hex.EncodeToString(raw)
	resp, err := probe.Get(s.URL() + "/v1/instance?nonce=" + nonce)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var out struct {
		Instance string `json:"instance"`
		Proof    string `json:"proof"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) != nil {
		return false
	}
	return out.Instance == s.Instance && hmac.Equal([]byte(out.Proof), []byte(server.InstanceProof(key, nonce)))
}

// Ensure makes sure the local server is running, starting it if needed. If
// another program holds the recorded port, the server moves to a free one.
func Ensure(home string) error {
	s, err := LoadState(home)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("no local handoff server on this machine yet; run /handoff:setup (or `handoff setup`)")
		}
		return err
	}
	if Ours(home, s) {
		return nil
	}
	unlock, err := lock(home)
	if err != nil {
		return err
	}
	defer unlock()
	if s, err = LoadState(home); err != nil {
		return err
	}
	if Ours(home, s) { // another session started it while we waited for the lock
		return nil
	}
	exe, err := Executable()
	if err != nil {
		return err
	}
	if _, err := instanceKey(home); err != nil { // state from before keys existed
		return err
	}
	logf, err := os.OpenFile(filepath.Join(home, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	// Another program can take the port between the check and the start, so
	// a server that exits straight away gets another go on the next port.
	for attempt := 0; attempt < 5; attempt++ {
		if !portFree(s.Port) {
			if s.Port, err = freePort(s.Port + 1); err != nil {
				return err
			}
		}
		beforeStart(s.Port)
		cmd := exec.Command(exe, "serve",
			"-addr", net.JoinHostPort(s.Listen, strconv.Itoa(s.Port)),
			"-instance", s.Instance,
			"-instance-key-file", KeyPath(home),
			"-data", filepath.Join(home, "handoffs.json"),
			"-tokens-file", TokensPath(home))
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Dir = home
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start local handoff server: %w", err)
		}
		s.PID = cmd.Process.Pid
		if err := SaveState(home, s); err != nil {
			return err
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		deadline := time.After(5 * time.Second)
	wait:
		for {
			if Ours(home, s) {
				return nil
			}
			select {
			case <-exited:
				break wait // most likely lost the port; try the next one
			case <-deadline:
				return fmt.Errorf("the local handoff server did not start within 5s; see %s", filepath.Join(home, "server.log"))
			case <-time.After(50 * time.Millisecond):
			}
		}
		if portFree(s.Port) {
			// It exited with the port still free, so the port was not the
			// problem. Keep the port and report the real cause.
			s.PID = 0
			_ = SaveState(home, s)
			return fmt.Errorf("the local handoff server exited as soon as it started; see %s", filepath.Join(home, "server.log"))
		}
	}
	return fmt.Errorf("the local handoff server could not find a port it could keep; see %s", filepath.Join(home, "server.log"))
}

// Stop stops the local server if it is running. It only signals the recorded
// process after confirming that our server is the one answering.
func Stop(home string) error {
	s, err := LoadState(home)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if s.PID <= 0 || !Ours(home, s) {
		return nil
	}
	if err := syscall.Kill(s.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if !Ours(home, s) {
			return nil
		}
	}
	return errors.New("the local handoff server did not stop within 5s")
}

// Connect returns a client for the project at dir. For a local project it
// starts the server if needed and uses the server's current address.
func Connect(dir string) (*client.Client, config.Config, error) {
	cfg, _, _, err := config.Resolve(dir)
	if err != nil {
		return nil, cfg, err
	}
	if cfg.Local {
		home, err := config.Home()
		if err != nil {
			return nil, cfg, err
		}
		if err := Ensure(home); err != nil {
			return nil, cfg, err
		}
		s, err := LoadState(home)
		if err != nil {
			return nil, cfg, err
		}
		cfg.URL = s.URL()
	}
	return &client.Client{BaseURL: strings.TrimRight(cfg.URL, "/"), Token: cfg.Token, HTTP: &http.Client{}}, cfg, nil
}
