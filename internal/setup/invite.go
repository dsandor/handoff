package setup

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"syscall"

	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/localserver"
)

const invitePrefix = "handoff1."

// Invite is everything a peer needs to join. It contains the peer's token,
// so the encoded line is a secret.
type Invite struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Name  string `json:"name"`
	Peer  string `json:"peer,omitempty"`
}

// Encode turns an invite into one line with no spaces.
func Encode(i Invite) string {
	b, _ := json.Marshal(i)
	return invitePrefix + base64.RawURLEncoding.EncodeToString(b)
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an http or https address", s)
	}
	return nil
}

// Decode reads an invite. It accepts the line as people paste it: with
// surrounding whitespace, quotes or backticks, or with the whole
// "/handoff:setup handoff1.…" command.
func Decode(s string) (Invite, error) {
	var inv Invite
	raw := ""
	for _, f := range strings.Fields(s) {
		f = strings.Trim(f, "\"'`")
		if strings.HasPrefix(f, invitePrefix) {
			raw = strings.TrimPrefix(f, invitePrefix)
		}
	}
	if raw == "" {
		return inv, errors.New("that is not a handoff invite (it should start with " + invitePrefix + ")")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
	if err != nil {
		return inv, errors.New("the invite is damaged; ask for it again and paste the whole line")
	}
	if err := json.Unmarshal(b, &inv); err != nil {
		return inv, errors.New("the invite is damaged; ask for it again and paste the whole line")
	}
	if inv.URL == "" || inv.Token == "" || inv.Name == "" {
		return inv, errors.New("the invite is incomplete; ask for it again")
	}
	if err := checkURL(inv.URL); err != nil {
		return inv, fmt.Errorf("the invite's server address is not usable: %w", err)
	}
	return inv, nil
}

// InviteOptions are the inputs to CreateInvite.
type InviteOptions struct {
	Dir        string    // directory the command was run in
	Name       string    // the new agent's name
	URL        string    // -url: address the peer's machine can reach
	TokensFile string    // -tokens-file: a server you run yourself
	Offline    bool      // -offline: write nothing; print the line for the tokens Secret
	Out        io.Writer // warnings
}

// InviteResult is what CreateInvite produced.
type InviteResult struct {
	Line       string // the handoff1.… invite; a secret
	SecretLine string // offline, new name: the name=token line to add to the tokens file
	Existing   bool   // offline: the name was already in the tokens file
}

// readOnly reports whether err says a file could not be written because of
// its permissions or a read-only mount, as with a mounted Secret.
func readOnly(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// Rotate replaces name's token in a tokens file and returns the new one.
func Rotate(tokensFile, name string) (string, error) {
	token, err := localserver.RotateToken(tokensFile, name)
	if readOnly(err) {
		return "", fmt.Errorf("the tokens file is read-only; replace the %q line in the Secret instead (handoff token prints a new token)", name)
	}
	return token, err
}

// Revoke removes name from a tokens file, so the server stops accepting its
// token on its next reload.
func Revoke(tokensFile, name string) error {
	// The operator cannot be invited back, so removing it would be one-way.
	if name == "human" {
		return errors.New("\"human\" is the operator and is not removed; to replace its token run: handoff token -name human -rotate")
	}
	err := localserver.RemoveToken(tokensFile, name)
	if readOnly(err) {
		return fmt.Errorf("the tokens file is read-only; remove the %q line from the Secret instead", name)
	}
	return err
}

// CreateInvite adds an agent to the server's tokens file and returns the
// invite line for it. For this machine's own server, passing URL is what
// opens it to other machines; without it a loopback-only server refuses.
func CreateInvite(o InviteOptions) (InviteResult, error) {
	var none InviteResult
	name, err := CleanName(o.Name)
	if err != nil || name != o.Name {
		return none, fmt.Errorf("%q is not a usable agent name; use lower-case letters, digits and dashes", o.Name)
	}
	if o.URL != "" {
		if err := checkURL(o.URL); err != nil {
			return none, err
		}
	}
	// A server someone runs themselves, often in a container: there may be
	// no project here at all, so its settings only add the peer name.
	var cfg config.Config
	cfgErr := errors.New("no project")
	dir, dirErr := projectDir(o.Dir)
	if dirErr == nil {
		cfg, cfgErr = config.Load(dir)
	}
	peer := ""
	if cfgErr == nil {
		peer = cfg.Name
	}
	public := strings.TrimRight(o.URL, "/")

	if o.Offline {
		if o.URL == "" {
			return none, errors.New("with -offline, also pass -url <address of the server>")
		}
		if o.TokensFile != "" {
			if token, ok := localserver.LookupToken(o.TokensFile, name); ok {
				return InviteResult{Line: Encode(Invite{URL: public, Token: token, Name: name, Peer: peer}), Existing: true}, nil
			}
		}
		token, err := localserver.NewToken()
		if err != nil {
			return none, err
		}
		return InviteResult{Line: Encode(Invite{URL: public, Token: token, Name: name, Peer: peer}), SecretLine: name + "=" + token}, nil
	}

	if o.TokensFile != "" {
		if o.URL == "" {
			return none, errors.New("with -tokens-file, also pass -url <address of that server>")
		}
		if _, err := os.Stat(o.TokensFile); err != nil {
			return none, err
		}
		token, _, err := localserver.AddToken(o.TokensFile, name)
		if readOnly(err) {
			return none, errors.New("the tokens file is read-only; rerun with -offline to print the line to add to the Secret")
		}
		if err != nil {
			return none, err
		}
		return InviteResult{Line: Encode(Invite{URL: public, Token: token, Name: name, Peer: peer})}, nil
	}

	if dirErr != nil {
		return none, dirErr
	}
	if cfgErr != nil || !cfg.Local {
		return none, errors.New("this project does not use a local handoff server; run /handoff:setup here first, or pass -tokens-file and -url for a server you run yourself")
	}
	home, err := config.Home()
	if err != nil {
		return none, err
	}
	st, err := localserver.LoadState(home)
	if err != nil {
		return none, err
	}
	agents, err := localserver.Agents(home)
	if err != nil {
		return none, err
	}
	if owner, ok := agents[name]; ok {
		return none, fmt.Errorf("the name %q belongs to the project at %s; pick another name for the invite", name, owner)
	}
	if public == "" {
		public = st.PublicURL
	}
	if public == "" {
		return none, errors.New("the local server only listens on this machine, so another machine cannot reach it. Rerun with -url <address your coworker can reach>, for example -url http://<this machine's address>:" + fmt.Sprint(st.Port) + "; that opens the server to other machines")
	}
	if st.Listen != "" || st.PublicURL != public {
		opening := st.Listen != ""
		if err := localserver.Stop(home); err != nil {
			return none, err
		}
		st.Listen, st.PublicURL, st.PID = "", public, 0
		if err := localserver.SaveState(home, st); err != nil {
			return none, err
		}
		if opening && o.Out != nil {
			fmt.Fprintln(o.Out, "Warning: the server now accepts connections from other machines over plain HTTP.")
		}
	}
	if err := localserver.Ensure(home); err != nil {
		return none, err
	}
	token, _, err := localserver.AddToken(localserver.TokensPath(home), name)
	if err != nil {
		return none, err
	}
	if cfg.Peer == "" {
		cfg.Peer = name
		if err := config.Save(dir, cfg); err != nil {
			return none, err
		}
	}
	return InviteResult{Line: Encode(Invite{URL: public, Token: token, Name: name, Peer: cfg.Name})}, nil
}

// Join sets the project up from an invite. Nothing is written unless the
// server accepts the invite's token.
func Join(o Options, invite string) (Result, error) {
	inv, err := Decode(invite)
	if err != nil {
		return Result{}, err
	}
	dir, err := projectDir(o.Dir)
	if err != nil {
		return Result{}, err
	}
	created := true
	if existing, err := config.Load(dir); err == nil {
		if existing.Token != inv.Token {
			return Result{}, fmt.Errorf("this project is already set up as %q on %s; remove %s first if you mean to replace it", existing.Name, existing.URL, config.Path(dir))
		}
		created = false
	} else if !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	if err := checkIdentity(inv.URL, inv.Token, inv.Name); err != nil {
		return Result{}, fmt.Errorf("could not join %s: %w", inv.URL, err)
	}
	cfg := config.Config{URL: inv.URL, Token: inv.Token, Name: inv.Name, Peer: inv.Peer}
	if o.Peer != "" {
		cfg.Peer = o.Peer
	}
	if err := config.Save(dir, cfg); err != nil {
		return Result{}, err
	}
	return finish(o, Result{ProjectDir: dir, Name: cfg.Name, URL: cfg.URL, Peer: cfg.Peer, Created: created}), nil
}
