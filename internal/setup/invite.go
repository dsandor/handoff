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
	Out        io.Writer // warnings
}

// CreateInvite adds an agent to the server's tokens file and returns the
// invite line for it. For this machine's own server, passing URL is what
// opens it to other machines; without it a loopback-only server refuses.
func CreateInvite(o InviteOptions) (string, error) {
	name, err := CleanName(o.Name)
	if err != nil || name != o.Name {
		return "", fmt.Errorf("%q is not a usable agent name; use lower-case letters, digits and dashes", o.Name)
	}
	if o.URL != "" {
		if err := checkURL(o.URL); err != nil {
			return "", err
		}
	}
	dir, err := projectDir(o.Dir)
	if err != nil {
		return "", err
	}
	cfg, cfgErr := config.Load(dir)

	if o.TokensFile != "" {
		if o.URL == "" {
			return "", errors.New("with -tokens-file, also pass -url <address of that server>")
		}
		if _, err := os.Stat(o.TokensFile); err != nil {
			return "", err
		}
		token, _, err := localserver.AddToken(o.TokensFile, name)
		if err != nil {
			return "", err
		}
		inv := Invite{URL: strings.TrimRight(o.URL, "/"), Token: token, Name: name}
		if cfgErr == nil {
			inv.Peer = cfg.Name
		}
		return Encode(inv), nil
	}

	if cfgErr != nil || !cfg.Local {
		return "", errors.New("this project does not use a local handoff server; run /handoff:setup here first, or pass -tokens-file and -url for a server you run yourself")
	}
	home, err := config.Home()
	if err != nil {
		return "", err
	}
	st, err := localserver.LoadState(home)
	if err != nil {
		return "", err
	}
	agents, err := localserver.Agents(home)
	if err != nil {
		return "", err
	}
	if owner, ok := agents[name]; ok {
		return "", fmt.Errorf("the name %q belongs to the project at %s; pick another name for the invite", name, owner)
	}
	public := strings.TrimRight(o.URL, "/")
	if public == "" {
		public = st.PublicURL
	}
	if public == "" {
		return "", errors.New("the local server only listens on this machine, so another machine cannot reach it. Rerun with -url <address your coworker can reach>, for example -url http://<this machine's address>:" + fmt.Sprint(st.Port) + "; that opens the server to other machines")
	}
	if st.Listen != "" || st.PublicURL != public {
		opening := st.Listen != ""
		if err := localserver.Stop(home); err != nil {
			return "", err
		}
		st.Listen, st.PublicURL, st.PID = "", public, 0
		if err := localserver.SaveState(home, st); err != nil {
			return "", err
		}
		if opening && o.Out != nil {
			fmt.Fprintln(o.Out, "Warning: the server now accepts connections from other machines over plain HTTP.")
		}
	}
	if err := localserver.Ensure(home); err != nil {
		return "", err
	}
	token, _, err := localserver.AddToken(localserver.TokensPath(home), name)
	if err != nil {
		return "", err
	}
	if cfg.Peer == "" {
		cfg.Peer = name
		if err := config.Save(dir, cfg); err != nil {
			return "", err
		}
	}
	return Encode(Invite{URL: public, Token: token, Name: name, Peer: cfg.Name}), nil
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
