// Package setup makes a project ready to send and receive handoffs: against
// the local server on this machine by default, or from an invite.
package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/localserver"
)

// Options are the inputs to Local, Join and Status.
type Options struct {
	Dir   string    // directory the command was run in
	Name  string    // -name: agent name instead of the directory name
	Peer  string    // -peer: who this project hands work to
	Agent string    // -agent: "claude" also allows handoff's tools in Claude Code
	Out   io.Writer // progress and warnings
}

// Result is what setup did, for the summary.
type Result struct {
	ProjectDir string
	Name       string
	URL        string
	Peer       string
	Local      bool     // uses this machine's own server
	Created    bool     // this run wrote the project's settings
	Paired     bool     // this run connected two local projects to each other
	Notes      []string // extra lines for the summary
	Others     []string // the other agents on a local server
}

var notNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// CleanName turns a directory name into an agent name.
func CleanName(s string) (string, error) {
	n := strings.Trim(notNameChars.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if n == "" || n == "human" || n == "all" { // "all" addresses every agent
		return "", fmt.Errorf("cannot use %q as an agent name; pass -name <name>", s)
	}
	return n, nil
}

// projectDir is where the settings live: the nearest directory that already
// has them, else dir itself.
func projectDir(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if pd, ok := config.Find(abs); ok {
		return pd, nil
	}
	return abs, nil
}

func checkIdentity(url, token, want string) error {
	c := &client.Client{BaseURL: strings.TrimRight(url, "/"), Token: token, HTTP: &http.Client{}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The server re-reads its tokens file at most once a second, so a token
	// added a moment ago can be refused briefly. Give it time to catch up.
	who, err := c.WhoAmI(ctx)
	for deadline := time.Now().Add(4 * time.Second); err != nil && strings.Contains(err.Error(), " 401") && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		who, err = c.WhoAmI(ctx)
	}
	if err != nil {
		return err
	}
	if want != "" && who != want {
		return fmt.Errorf("the server knows this token as %q, not %q", who, want)
	}
	return nil
}

func envNotes(dir string) []string {
	_, _, overridden, _ := config.Resolve(dir)
	var notes []string
	for _, k := range overridden {
		notes = append(notes, k+" in the environment overrides .handoff/config.json; remove it from your environment or .claude/settings.local.json to use the settings above")
	}
	return notes
}

// Local sets the project up against this machine's own server, creating the
// server's state on first use. Running it again changes nothing that exists.
func Local(o Options) (Result, error) {
	dir, err := projectDir(o.Dir)
	if err != nil {
		return Result{}, err
	}
	home, err := config.Home()
	if err != nil {
		return Result{}, err
	}
	cfg, err := config.Load(dir)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	res := Result{ProjectDir: dir}
	if exists && o.Name != "" && o.Name != cfg.Name {
		return Result{}, fmt.Errorf("this project is already set up as %q; to rename it, remove %s and run setup again with -name", cfg.Name, filepath.Dir(config.Path(dir)))
	}

	if exists && !cfg.Local {
		// Joined from an invite earlier: check it, change nothing.
		if err := checkIdentity(cfg.URL, cfg.Token, cfg.Name); err != nil {
			return Result{}, fmt.Errorf("this project is set up for %s but the check failed: %w", cfg.URL, err)
		}
		if o.Peer != "" && o.Peer != cfg.Peer {
			cfg.Peer = o.Peer
			if err := config.Save(dir, cfg); err != nil {
				return Result{}, err
			}
		}
		res.Name, res.URL, res.Peer = cfg.Name, cfg.URL, cfg.Peer
		return finish(o, res), nil
	}

	if _, err := localserver.Init(home); err != nil {
		return Result{}, err
	}
	if err := localserver.Ensure(home); err != nil {
		return Result{}, err
	}
	st, err := localserver.LoadState(home)
	if err != nil {
		return Result{}, err
	}
	agents, err := localserver.Agents(home)
	if err != nil {
		return Result{}, err
	}
	tokens := localserver.TokensPath(home)

	if !exists {
		name := o.Name
		if name == "" {
			name = filepath.Base(dir)
		}
		if name, err = CleanName(name); err != nil {
			return Result{}, err
		}
		if owner, taken := agents[name]; taken && owner != dir {
			return Result{}, fmt.Errorf("the name %q is already used by %s; pass -name <name> to pick another", name, owner)
		}
		if _, taken := localserver.LookupToken(tokens, name); taken && agents[name] != dir {
			return Result{}, fmt.Errorf("the name %q is already used by another agent on this server; pass -name <name> to pick another", name)
		}
		if o.Peer != "" {
			if err := knownPeer(tokens, o.Peer, name); err != nil {
				return Result{}, err
			}
		}
		token, _, err := localserver.AddToken(tokens, name)
		if err != nil {
			return Result{}, err
		}
		if err := localserver.SetAgent(home, name, dir); err != nil {
			return Result{}, err
		}
		if agents, err = localserver.Agents(home); err != nil {
			return Result{}, err
		}
		cfg = config.Config{URL: st.URL(), Token: token, Name: name, Local: true}
		res.Created = true
	} else if o.Peer != "" {
		if err := knownPeer(tokens, o.Peer, cfg.Name); err != nil {
			return Result{}, err
		}
	}
	cfg.URL = st.URL()

	// Who does this project hand work to?
	var others []string
	for n := range agents {
		if n != cfg.Name {
			others = append(others, n)
		}
	}
	sort.Strings(others)
	switch {
	case o.Peer != "":
		cfg.Peer = o.Peer
	case cfg.Peer == "" && len(others) == 1:
		cfg.Peer = others[0]
	case cfg.Peer == "" && len(others) > 1:
		res.Notes = append(res.Notes, "other agents here: "+strings.Join(others, ", ")+". Your agent addresses them by name; -peer <name> only sets a default.")
	}
	res.Others = others
	if err := config.Save(dir, cfg); err != nil {
		return Result{}, err
	}
	// If the peer is a local project with no peer of its own, point it back.
	if otherDir, ok := agents[cfg.Peer]; ok && cfg.Peer != "" {
		if other, err := config.Load(otherDir); err == nil && other.Local && other.Peer == "" {
			other.Peer = cfg.Name
			if err := config.Save(otherDir, other); err == nil {
				res.Paired = true
			}
		}
	}
	if err := checkIdentity(cfg.URL, cfg.Token, cfg.Name); err != nil {
		return Result{}, fmt.Errorf("settings written, but the local server did not accept them: %w", err)
	}
	res.Name, res.URL, res.Peer, res.Local = cfg.Name, cfg.URL, cfg.Peer, true
	return finish(o, res), nil
}

func knownPeer(tokensFile, peer, self string) error {
	if peer == self {
		return errors.New("-peer cannot be this project's own name")
	}
	if _, ok := localserver.LookupToken(tokensFile, peer); !ok || peer == "human" {
		return fmt.Errorf("no agent named %q on this server", peer)
	}
	return nil
}

// finish adds the notes every successful setup shares.
func finish(o Options, res Result) Result {
	res.Notes = append(res.Notes, envNotes(res.ProjectDir)...)
	if o.Agent == "claude" {
		res.Notes = append(res.Notes, allowClaude(res.ProjectDir)...)
	}
	return res
}

// Status reports the settings in effect without changing anything.
func Status(o Options) (Result, error) {
	dir, err := projectDir(o.Dir)
	if err != nil {
		return Result{}, err
	}
	cfg, pd, overridden, err := config.Resolve(dir)
	if err != nil {
		return Result{}, err
	}
	res := Result{ProjectDir: pd, Name: cfg.Name, URL: cfg.URL, Peer: cfg.Peer, Local: cfg.Local}
	localIsOurs := false
	if cfg.Local {
		if home, err := config.Home(); err == nil {
			if st, err := localserver.LoadState(home); err == nil {
				res.URL = st.URL()
				localIsOurs = localserver.Ours(home, st)
			}
		}
	}
	for _, k := range overridden {
		res.Notes = append(res.Notes, k+" in the environment overrides .handoff/config.json")
	}
	if cfg.Local && !localIsOurs {
		// Whatever is on that port, if anything, is not our server: do not
		// send it the token.
		res.Notes = append(res.Notes, "the local server is not running; it starts when a handoff command needs it")
		return res, nil
	}
	c := &client.Client{BaseURL: strings.TrimRight(res.URL, "/"), Token: cfg.Token, HTTP: &http.Client{}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	switch who, err := c.WhoAmI(ctx); {
	case err != nil && cfg.Local:
		res.Notes = append(res.Notes, "the local server is not running; it starts when a handoff command needs it")
	case err != nil:
		res.Notes = append(res.Notes, "the server did not answer: "+err.Error())
	case res.Name == "":
		res.Name = who
	}
	return res, nil
}

// Print writes the summary. It never includes a token.
func Print(w io.Writer, r Result) {
	if r.Created {
		fmt.Fprintln(w, "handoff is set up for this repo.")
	} else {
		fmt.Fprintln(w, "handoff is already set up for this repo.")
	}
	server := r.URL
	if r.Local {
		server += " (local, starts itself when needed)"
	}
	peer := r.Peer
	switch {
	case peer == "" && len(r.Others) > 0:
		peer = "none set (other agents: " + strings.Join(r.Others, ", ") + ")"
	case peer == "":
		peer = "none yet"
	case r.Paired:
		peer += " (paired; " + r.Peer + " now points at " + r.Name + ")"
	}
	fmt.Fprintf(w, "  agent:   %s\n  server:  %s\n  peer:    %s\n", r.Name, server, peer)
	for _, n := range r.Notes {
		fmt.Fprintln(w, "Note: "+n)
	}
	if r.Peer == "" && r.Local && len(r.Others) == 0 {
		fmt.Fprintln(w, "Next: run /handoff:setup in the other repo on this machine,")
		fmt.Fprintln(w, "or run /handoff:setup invite <name> -url <address they can reach> to connect a coworker.")
	}
}
