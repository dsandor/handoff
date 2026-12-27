// Package server exposes the handoff store over HTTP. Each agent has a
// bearer token; the token decides who the caller is, so "from" can't be spoofed.
package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dsandor/handoff/internal/secrets"
	"github.com/dsandor/handoff/internal/store"
)

// MaxWait caps a single long-poll.
const MaxWait = 10 * time.Minute

// HumanName is the reserved agent name for the human operator. Its token can
// see every thread, post notes into them, and close them.
const HumanName = "human"

// AllAgents as a recipient sends an fyi to every other agent.
const AllAgents = store.AllAgents

//go:embed dashboard.html
var dashboardHTML []byte

// Options configure the server.
type Options struct {
	AllowSecrets bool // skip the secret-looking-text check
	// TokensFile, when set, is re-read when a request carries an unknown
	// token and the file has changed, so agents can be added without a restart.
	TokensFile string
	// Instance, when set, is served without authentication at /v1/instance so
	// a client can tell this server from another program on the same port
	// before it sends a token. It is not a secret.
	Instance string
	// InstanceKey, when set, lets the server prove it is the one that holds
	// the key: /v1/instance?nonce=N answers with InstanceProof(key, N). The
	// id alone can be read and replayed by another program; the key cannot.
	InstanceKey []byte
}

// InstanceProof is HMAC-SHA256(key, nonce) in hex.
func InstanceProof(key []byte, nonce string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(nonce))
	return hex.EncodeToString(m.Sum(nil))
}

type presence struct {
	lastSeen time.Time
	waiting  int
}

type srv struct {
	st     *store.Store
	tokens map[string]string // token -> agent
	opts   Options

	mu   sync.Mutex
	pres map[string]*presence

	reloadAt    time.Time // last time the tokens file was checked
	reloadMtime time.Time // its modification time at the last successful load
	reloadErr   string    // last parse error, logged once
}

// ParseTokens reads name=token lines. Blank lines and lines starting with #
// are skipped. A token must be at least 16 characters.
func ParseTokens(lines []string) (map[string]string, error) {
	agents := map[string]string{}
	entry := 0
	for _, pair := range lines {
		pair = strings.TrimSpace(pair)
		if pair == "" || strings.HasPrefix(pair, "#") {
			continue
		}
		entry++
		name, tok, ok := strings.Cut(pair, "=")
		name, tok = strings.TrimSpace(name), strings.TrimSpace(tok)
		if !ok {
			// Without "=" the whole line may be a token, so it is not
			// repeated: this error is logged.
			return nil, fmt.Errorf("bad token entry %d: no \"=\"; want name=token", entry)
		}
		if name == "" || len(tok) < 16 {
			return nil, fmt.Errorf("bad token entry for %q: want name=token with a token of at least 16 characters (use `handoff token`)", name)
		}
		agents[name] = tok
	}
	return agents, nil
}

// setTokens replaces the token table and adds presence for new agents.
// Callers hold s.mu.
func (s *srv) setTokens(agentTokens map[string]string) {
	s.tokens = map[string]string{}
	for agent := range s.pres {
		if _, ok := agentTokens[agent]; !ok {
			delete(s.pres, agent) // removed from the file: no longer an agent
		}
	}
	for agent, tok := range agentTokens {
		s.tokens[tok] = agent
		if s.pres[agent] == nil {
			s.pres[agent] = &presence{}
		}
		if agent == HumanName {
			s.st.SetObserver(agent)
		}
	}
}

// lookup returns the agent for a token, or "".
func (s *srv) lookup(got string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	agent := ""
	for tok, a := range s.tokens {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(got)) == 1 {
			agent = a
		}
	}
	return agent
}

// reload re-reads the tokens file if it changed. It runs at most once a
// second, and a file that does not parse leaves the current tokens in place.
func (s *srv) reload() {
	if s.opts.TokensFile == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.reloadAt) < time.Second {
		return
	}
	s.reloadAt = time.Now()
	fi, err := os.Stat(s.opts.TokensFile)
	if err != nil || fi.ModTime().Equal(s.reloadMtime) {
		return
	}
	b, err := os.ReadFile(s.opts.TokensFile)
	if err != nil {
		return
	}
	agents, err := ParseTokens(strings.Split(string(b), "\n"))
	if err == nil && len(agents) == 0 {
		err = errors.New("no agents")
	}
	if err != nil {
		if s.reloadErr != err.Error() {
			s.reloadErr = err.Error()
			log.Printf("tokens file %s not reloaded: %v", s.opts.TokensFile, err)
		}
		return
	}
	s.reloadErr = ""
	s.reloadMtime = fi.ModTime()
	s.setTokens(agents)
	log.Printf("tokens file reloaded: %d agent(s)", len(agents))
}

// New returns the HTTP handler. agentTokens maps agent name -> token.
func New(st *store.Store, agentTokens map[string]string, opts Options) http.Handler {
	s := &srv{st: st, tokens: map[string]string{}, opts: opts, pres: map[string]*presence{}}
	s.setTokens(agentTokens)
	if opts.TokensFile != "" {
		if fi, err := os.Stat(opts.TokensFile); err == nil {
			s.reloadMtime = fi.ModTime()
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'")
		w.Write(dashboardHTML)
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /v1/instance", func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Instance == "" {
			writeErr(w, http.StatusNotFound, "no instance id")
			return
		}
		out := map[string]any{"instance": s.opts.Instance}
		if nonce := r.URL.Query().Get("nonce"); nonce != "" && len(nonce) <= 128 && len(s.opts.InstanceKey) > 0 {
			out["proof"] = InstanceProof(s.opts.InstanceKey, nonce)
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.Handle("GET /v1/whoami", s.auth(s.whoami))
	mux.Handle("GET /v1/agents", s.auth(s.agents))
	mux.Handle("POST /v1/handoffs", s.auth(s.create))
	mux.Handle("GET /v1/inbox", s.auth(s.inbox))
	mux.Handle("GET /v1/search", s.auth(s.search))
	mux.Handle("GET /v1/handoffs/{id}", s.auth(s.get))
	mux.Handle("POST /v1/handoffs/{id}/claim", s.auth(s.claim))
	mux.Handle("POST /v1/handoffs/{id}/complete", s.auth(s.complete))
	mux.Handle("GET /v1/threads", s.auth(s.threads))
	mux.Handle("GET /v1/threads/{id}", s.auth(s.thread))
	return logRequests(mux)
}

func (s *srv) auth(next func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Checked on every request (at most once a second), so a token
		// removed from the file stops working and a new one starts working.
		s.reload()
		agent := s.lookup(got)
		if agent == "" {
			writeErr(w, http.StatusUnauthorized, "missing or unknown bearer token")
			return
		}
		// The dashboard polls; don't let that count as the agent being around.
		if r.Header.Get("X-Handoff-Client") != "dashboard" {
			s.mu.Lock()
			if p := s.pres[agent]; p != nil {
				p.lastSeen = time.Now().UTC()
			}
			s.mu.Unlock()
		}
		next(w, r, agent)
	})
}

func (s *srv) whoami(w http.ResponseWriter, _ *http.Request, agent string) {
	writeJSON(w, http.StatusOK, map[string]any{"agent": agent, "human": agent == HumanName})
}

func (s *srv) agents(w http.ResponseWriter, _ *http.Request, _ string) {
	out := []store.AgentInfo{}
	s.mu.Lock()
	for name, p := range s.pres {
		a := store.AgentInfo{Name: name, Human: name == HumanName, Waiting: p.waiting > 0}
		if !p.lastSeen.IsZero() {
			t := p.lastSeen
			a.LastSeen = &t
		}
		out = append(out, a)
	}
	s.mu.Unlock()
	for i := range out {
		out[i].Pending, out[i].Claimed = s.st.Counts(out[i].Name)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (s *srv) create(w http.ResponseWriter, r *http.Request, agent string) {
	var in store.Handoff
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	in.From = agent
	all := in.To == AllAgents
	if all && in.Kind != store.KindFYI {
		writeErr(w, http.StatusBadRequest, "to=all is only for kind=fyi; a request, question or answer goes to one named agent")
		return
	}
	// The human may close a task whatever became of the agent it names: the
	// store tells every agent that took part.
	humanClose := agent == HumanName && in.Kind == store.KindDone
	if !all && !humanClose && !s.known(in.To) {
		writeErr(w, http.StatusBadRequest, "unknown recipient "+strconv.Quote(in.To))
		return
	}
	if !s.opts.AllowSecrets {
		if found := secrets.Find(in.Title + "\n" + in.Body + "\n" + strings.Join(in.Refs, "\n")); len(found) > 0 {
			writeErr(w, http.StatusUnprocessableEntity,
				"refused: the handoff looks like it contains a secret ("+strings.Join(found, ", ")+
					"). Nothing was stored. Remove the credential (describe where it lives instead) and send again.")
			return
		}
	}
	if all {
		list, err := s.st.Broadcast(in, s.others(agent))
		if err != nil {
			storeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, list[0])
		return
	}
	h, err := s.st.Create(in)
	if err != nil {
		storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, h)
}

// others lists every agent except the given one and the human, sorted.
func (s *srv) others(agent string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for name := range s.pres {
		if name != agent && name != HumanName {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (s *srv) inbox(w http.ResponseWriter, r *http.Request, agent string) {
	status := r.URL.Query().Get("status")
	if status == "" {
		status = store.StatusPending
	}
	if status == "all" {
		status = ""
	}
	wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	if wait > 0 && status == store.StatusPending {
		d := time.Duration(wait) * time.Second
		if d > MaxWait {
			d = MaxWait
		}
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		s.setWaiting(agent, +1)
		list := s.st.Wait(ctx, agent) // a wait is for work: fyi never ends it
		s.setWaiting(agent, -1)
		writeJSON(w, http.StatusOK, map[string]any{"handoffs": list})
		return
	}
	var list []store.Handoff
	switch r.URL.Query().Get("fyi") {
	case "only":
		list = s.st.ListFYI(agent, status)
	case "exclude":
		list = s.st.ListWork(agent, status)
	default:
		list = s.st.List(agent, status)
	}
	writeJSON(w, http.StatusOK, map[string]any{"handoffs": list})
}

func (s *srv) setWaiting(agent string, d int) {
	s.mu.Lock()
	if p := s.pres[agent]; p != nil { // nil if the agent was removed meanwhile
		p.waiting += d
		p.lastSeen = time.Now().UTC()
	}
	s.mu.Unlock()
}

func (s *srv) search(w http.ResponseWriter, r *http.Request, agent string) {
	writeJSON(w, http.StatusOK, map[string]any{"handoffs": s.st.Search(agent, r.URL.Query().Get("q"), 20)})
}

func (s *srv) get(w http.ResponseWriter, r *http.Request, agent string) {
	h, err := s.st.Get(r.PathValue("id"), agent)
	if err != nil {
		storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *srv) claim(w http.ResponseWriter, r *http.Request, agent string) {
	h, err := s.st.Claim(r.PathValue("id"), agent)
	if err != nil {
		storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *srv) complete(w http.ResponseWriter, r *http.Request, agent string) {
	h, err := s.st.Complete(r.PathValue("id"), agent)
	if err != nil {
		storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *srv) threads(w http.ResponseWriter, _ *http.Request, agent string) {
	writeJSON(w, http.StatusOK, map[string]any{"threads": s.st.Threads(agent)})
}

func (s *srv) thread(w http.ResponseWriter, r *http.Request, agent string) {
	list, err := s.st.Thread(r.PathValue("id"), agent)
	if err != nil {
		storeErr(w, err)
		return
	}
	sum, _ := s.st.Summary(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"handoffs": list, "summary": sum})
}

func (s *srv) known(agent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.pres[agent]
	return ok
}

func storeErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, store.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, store.ErrForbidden):
		code = http.StatusForbidden
	case errors.Is(err, store.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrHopLimit):
		code = http.StatusConflict
	}
	writeErr(w, code, err.Error())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		// Health checks arrive every few seconds and would bury the rest.
		if r.Header.Get("X-Handoff-Client") != "dashboard" && r.URL.Path != "/healthz" {
			log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}
