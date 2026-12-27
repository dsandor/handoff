// Command handoff is a tiny server + agent toolkit that lets two Claude Code
// agents in different repos pass work back and forth.
//
//	handoff serve                 run the server
//	handoff mcp                   stdio MCP server (used by the Claude Code plugin)
//	handoff hook stop|session-start   Claude Code hooks (used by the plugin)
//	handoff watch                 headless: run `claude -p` for each incoming handoff
//	handoff send|inbox|thread|threads|peers   manual CLI
//	handoff export                write threads to markdown files (audit trail)
//	handoff invite|revoke         add or remove an agent
//	handoff token                 print a random token, or with -name an existing one
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/config"
	"github.com/dsandor/handoff/internal/format"
	"github.com/dsandor/handoff/internal/hook"
	"github.com/dsandor/handoff/internal/localserver"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/server"
	"github.com/dsandor/handoff/internal/setup"
	"github.com/dsandor/handoff/internal/store"
	"github.com/dsandor/handoff/internal/watch"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "setup":
		setupCmd(args)
	case "invite":
		inviteCmd(args)
	case "stop":
		stopCmd()
	case "serve":
		serve(args)
	case "mcp":
		// Settings are resolved on every tool call, so tools start working as
		// soon as `handoff setup` has run, without restarting the session.
		dir := format.ProjectDir()
		srv := mcp.NewLazy(dir, func() (*client.Client, string, error) {
			c, cfg, err := localserver.Connect(dir)
			return c, cfg.Peer, err
		})
		if err := srv.Serve(os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
	case "hook":
		if len(args) < 1 {
			usage()
		}
		switch args[0] {
		case "stop":
			hook.Stop(os.Stdin, os.Stdout)
		case "session-start":
			hook.SessionStart(os.Stdin, os.Stdout)
		default:
			usage()
		}
	case "watch":
		watchCmd(args)
	case "send":
		send(args)
	case "inbox":
		inbox(args)
	case "thread":
		thread(args)
	case "threads":
		list, err := mustClient().Threads(context.Background())
		if err != nil {
			log.Fatal(err)
		}
		for _, t := range list {
			fmt.Println(format.ThreadLine(t))
		}
	case "peers":
		list, err := mustClient().Agents(context.Background())
		if err != nil {
			log.Fatal(err)
		}
		for _, p := range list {
			state := "idle"
			if p.Waiting {
				state = "listening"
			}
			fmt.Printf("%s: %s, %d pending, %d in progress\n", p.Name, state, p.Pending, p.Claimed)
		}
	case "export":
		export(args)
	case "token":
		tokenCmd(args)
	case "revoke":
		revokeCmd(args)
	case "version":
		fmt.Println("handoff " + version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: handoff <setup|invite|revoke|stop|serve|mcp|hook|watch|send|inbox|thread|threads|peers|export|token|version> [flags]`)
	os.Exit(2)
}

// flagsFirst moves positional arguments after the flags, so both
// `invite web -url U` and `invite -url U web` work. valued names the flags
// that take a value.
func flagsFirst(args []string, valued ...string) []string {
	takes := map[string]bool{}
	for _, v := range valued {
		takes[v] = true
	}
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			rest = append(rest, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if !strings.Contains(name, "=") && takes[name] && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(append(flags, "--"), rest...)
}

func setupCmd(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: handoff setup [-name N] [-peer P] [-status] [invite]\n\nWith no invite, sets this project up against a handoff server on this\nmachine, starting one if needed. With an invite, joins the server it names.")
		fs.PrintDefaults()
	}
	name := fs.String("name", "", "agent name for this project (default: the directory name)")
	peer := fs.String("peer", "", "agent this project hands work to (default: the only other agent, if there is exactly one)")
	agent := fs.String("agent", "", "set to \"claude\" to also allow handoff's tools in .claude/settings.local.json")
	status := fs.Bool("status", false, "show the current setup and change nothing")
	_ = fs.Parse(flagsFirst(args, "name", "peer", "agent"))
	o := setup.Options{Dir: format.ProjectDir(), Name: *name, Peer: *peer, Agent: *agent, Out: os.Stderr}
	var res setup.Result
	var err error
	switch {
	case *status:
		res, err = setup.Status(o)
	case fs.NArg() > 0:
		res, err = setup.Join(o, strings.Join(fs.Args(), " "))
	default:
		res, err = setup.Local(o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "handoff setup: "+err.Error())
		os.Exit(1)
	}
	if *status {
		res.Created = false
	}
	setup.Print(os.Stdout, res)
}

// stopCmd stops this machine's local server. It is not an uninstall: the
// server starts again the next time a handoff command needs it.
func stopCmd() {
	home, err := config.Home()
	if err != nil {
		log.Fatal(err)
	}
	st, err := localserver.LoadState(home)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("There is no local handoff server on this machine.")
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if !localserver.Ours(home, st) {
		fmt.Println("The local handoff server is not running.")
		return
	}
	if err := localserver.Stop(home); err != nil {
		fmt.Fprintln(os.Stderr, "handoff stop: "+err.Error())
		os.Exit(1)
	}
	fmt.Println("Stopped the local handoff server at " + st.URL() + ". Handoffs and tokens are kept.")
	fmt.Println("It starts again when a handoff command needs it.")
}

func inviteCmd(args []string) {
	fs := flag.NewFlagSet("invite", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: handoff invite <name> [-url U] [-tokens-file F] [-offline]\n\nAdds an agent called <name> and prints the line they paste to join.")
		fs.PrintDefaults()
	}
	url := fs.String("url", "", "address the other machine can reach this server at; for a local server this opens it to other machines (default for a server you run yourself: HANDOFF_PUBLIC_URL)")
	tokensFile := fs.String("tokens-file", os.Getenv("HANDOFF_TOKENS_FILE"), "tokens file of a server you run yourself (needs -url)")
	offline := fs.Bool("offline", false, "write nothing: print the line to add to the tokens file (for tokens kept in a Kubernetes Secret) and the invite")
	_ = fs.Parse(flagsFirst(args, "url", "tokens-file"))
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}
	// HANDOFF_PUBLIC_URL only stands in for -url with a server you run
	// yourself. Opening this machine's local server stays an explicit -url.
	if *url == "" && (*tokensFile != "" || *offline) {
		*url = os.Getenv("HANDOFF_PUBLIC_URL")
	}
	name := fs.Arg(0)
	inv, err := setup.CreateInvite(setup.InviteOptions{Dir: format.ProjectDir(), Name: name, URL: *url, TokensFile: *tokensFile, Offline: *offline, Out: os.Stderr})
	if err != nil {
		fmt.Fprintln(os.Stderr, "handoff invite: "+err.Error())
		os.Exit(1)
	}
	switch {
	case inv.SecretLine != "":
		fmt.Println("Add this line to the tokens Secret. It is a token; treat it as a secret.")
		fmt.Println("  " + inv.SecretLine)
		fmt.Println("Then send this line to your coworker. The invite works once the Secret is updated.")
	case inv.Existing:
		fmt.Println(name + " is already in the tokens file; no Secret change is needed.")
		fmt.Println("Send this line to your coworker. It contains their token; treat it as a secret.")
	default:
		fmt.Println("Send this line to your coworker. It contains their token; treat it as a secret.")
	}
	fmt.Println("  /handoff:setup " + inv.Line)
}

// tokenCmd prints a new random token, or with -name the token a tokens file
// already holds for that name.
func tokenCmd(args []string) {
	fs := flag.NewFlagSet("token", flag.ExitOnError)
	name := fs.String("name", "", "print this name's existing token from the tokens file, without creating one")
	tokensFile := fs.String("tokens-file", os.Getenv("HANDOFF_TOKENS_FILE"), "tokens file to read with -name")
	rotate := fs.Bool("rotate", false, "with -name: replace that name's token in the tokens file and print the new one")
	_ = fs.Parse(args)
	if *name == "" {
		tok, err := localserver.NewToken()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(tok)
		return
	}
	if *tokensFile == "" {
		fmt.Fprintln(os.Stderr, "handoff token: with -name, also pass -tokens-file <file> or set HANDOFF_TOKENS_FILE")
		os.Exit(1)
	}
	if *rotate {
		// Only the operator may be added this way; agents join by invite.
		if _, ok := localserver.LookupToken(*tokensFile, *name); !ok && *name != "human" {
			fmt.Fprintf(os.Stderr, "handoff token: no %q in %s; add an agent with: handoff invite %s\n", *name, *tokensFile, *name)
			os.Exit(1)
		}
		tok, err := setup.Rotate(*tokensFile, *name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "handoff token: "+err.Error())
			os.Exit(1)
		}
		fmt.Println(tok)
		return
	}
	tok, ok := localserver.LookupToken(*tokensFile, *name)
	if !ok {
		fmt.Fprintf(os.Stderr, "handoff token: no %q in %s\n", *name, *tokensFile)
		os.Exit(1)
	}
	fmt.Println(tok)
}

// revokeCmd removes a name from a tokens file.
func revokeCmd(args []string) {
	fs := flag.NewFlagSet("revoke", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: handoff revoke <name> [-tokens-file F]\n\nRemoves <name> from the tokens file of a server you run yourself. The server stops accepting its token within a second or two.")
		fs.PrintDefaults()
	}
	tokensFile := fs.String("tokens-file", os.Getenv("HANDOFF_TOKENS_FILE"), "tokens file of a server you run yourself")
	_ = fs.Parse(flagsFirst(args, "tokens-file"))
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}
	if *tokensFile == "" {
		fmt.Fprintln(os.Stderr, "handoff revoke: pass -tokens-file <file> or set HANDOFF_TOKENS_FILE")
		os.Exit(1)
	}
	if err := setup.Revoke(*tokensFile, fs.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "handoff revoke: "+err.Error())
		os.Exit(1)
	}
	fmt.Println("revoked " + fs.Arg(0))
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", envOr("HANDOFF_ADDR", ":8787"), "listen address")
	data := fs.String("data", envOr("HANDOFF_DATA", "handoffs.json"), "JSON file for persistence (empty = memory only)")
	tokens := fs.String("tokens", os.Getenv("HANDOFF_TOKENS"), "agent tokens: name=token,name=token (prefer -tokens-file)")
	tokensFile := fs.String("tokens-file", os.Getenv("HANDOFF_TOKENS_FILE"), "file with one name=token per line; the name \"human\" is the operator")
	initDefault := false
	if v := os.Getenv("HANDOFF_INIT_TOKENS"); v != "" {
		var err error
		if initDefault, err = strconv.ParseBool(v); err != nil {
			log.Fatalf("HANDOFF_INIT_TOKENS=%q is not a yes or no; use 1 or 0", v)
		}
	}
	initTokens := fs.Bool("init-tokens", initDefault, "create the tokens file with an operator token if it does not exist (needs -tokens-file)")
	allowSecrets := fs.Bool("allow-secrets", false, "do not reject handoffs that contain secret-looking text")
	maxHops := fs.Int("max-hops", 60, "max handoffs in one task, counted across all its agents, before they must stop")
	claimTTL := fs.Duration("claim-ttl", 0, "requeue claims older than this (0 = never)")
	instance := fs.String("instance", "", "id served at /v1/instance so clients can recognise this server (set by `handoff setup`)")
	instanceKeyFile := fs.String("instance-key-file", "", "file holding the key this server proves itself with at /v1/instance (set by `handoff setup`)")
	_ = fs.Parse(args)

	if *initTokens {
		if *tokensFile == "" {
			log.Fatal("-init-tokens needs -tokens-file (or HANDOFF_TOKENS_FILE): the file to create")
		}
		created, err := localserver.InitTokens(*tokensFile)
		if err != nil {
			log.Fatal(err)
		}
		if created {
			log.Printf("created tokens file %s with an operator token; show it with: handoff token -name human", *tokensFile)
		}
	}
	pairs := strings.Split(*tokens, ",")
	if *tokensFile != "" {
		b, err := os.ReadFile(*tokensFile)
		if err != nil {
			log.Fatal(err)
		}
		pairs = append(pairs, strings.Split(string(b), "\n")...)
	}
	agents, err := server.ParseTokens(pairs)
	if err != nil {
		log.Fatal(err)
	}
	// One entry is enough to start: with -tokens-file, agents added to the
	// file later are picked up without a restart.
	if len(agents) < 1 {
		log.Fatal("need at least one agent, e.g. -tokens-file with a line api=<token> (generate tokens with `handoff token`)")
	}
	var instanceKey []byte
	if *instanceKeyFile != "" {
		if instanceKey, err = os.ReadFile(*instanceKeyFile); err != nil {
			log.Fatal(err)
		}
	}
	st, err := store.Open(*data, *maxHops)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *claimTTL > 0 {
		go func() {
			t := time.NewTicker(time.Minute)
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if n := st.RequeueStale(*claimTTL); n > 0 {
						log.Printf("requeued %d stale claim(s)", n)
					}
				}
			}
		}()
	}
	names := make([]string, 0, len(agents))
	for n := range agents {
		names = append(names, n)
	}
	srv := &http.Server{Addr: *addr, Handler: server.New(st, agents, server.Options{AllowSecrets: *allowSecrets, TokensFile: *tokensFile, Instance: *instance, InstanceKey: instanceKey}), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("handoff server on %s, agents %v, data %q", *addr, names, *data)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func watchCmd(args []string) {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	dir := fs.String("dir", ".", "repository to run the agent in")
	command := fs.String("cmd", "claude -p --permission-mode acceptEdits", "agent command; the handoff prompt is appended as the last argument")
	once := fs.Bool("once", false, "handle one handoff and exit")
	_ = fs.Parse(args)
	c := mustClient()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := watch.Run(ctx, c, watch.Options{Dir: *dir, Command: strings.Fields(*command), Once: *once}); err != nil {
		log.Fatal(err)
	}
}

func send(args []string) {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	to := fs.String("to", "", "recipient; `all` for kind=fyi (default: the sender of -reply-to, else this project's peer)")
	kind := fs.String("kind", "request", "request|response|verified|answer|question|fyi|done|needs_human")
	inThread := fs.String("thread", "", "id of an existing task to post into")
	title := fs.String("title", "", "title")
	bodyFile := fs.String("body-file", "-", "markdown body file (- = stdin)")
	replyTo := fs.String("reply-to", "", "handoff id being answered")
	_ = fs.Parse(args)
	var body []byte
	var err error
	if *bodyFile == "-" {
		body, err = io.ReadAll(os.Stdin)
	} else {
		body, err = os.ReadFile(*bodyFile)
	}
	if err != nil {
		log.Fatal(err)
	}
	c, cfg := connect()
	rcpt, err := mcp.ResolveTo(context.Background(), c, *to, *replyTo, *inThread, cfg.Peer)
	if err != nil {
		log.Fatal(err)
	}
	h, err := c.Send(context.Background(), store.Handoff{To: rcpt, Kind: *kind, Title: *title, Body: string(body), ReplyTo: *replyTo, Thread: *inThread})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(format.Summary(h))
}

func inbox(args []string) {
	fs := flag.NewFlagSet("inbox", flag.ExitOnError)
	status := fs.String("status", "pending", "pending|claimed|completed|all")
	_ = fs.Parse(args)
	list, err := mustClient().Inbox(context.Background(), *status, 0)
	if err != nil {
		log.Fatal(err)
	}
	for _, h := range list {
		fmt.Println(format.Summary(h))
	}
}

func thread(args []string) {
	if len(args) != 1 {
		log.Fatal("usage: handoff thread <thread-id>")
	}
	list, err := mustClient().Thread(context.Background(), args[0])
	if err != nil {
		log.Fatal(err)
	}
	for _, h := range list {
		fmt.Printf("== %s\n%s\n\n", format.Summary(h), strings.TrimSpace(h.Body))
	}
}

func export(args []string) {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	dir := fs.String("dir", "handoffs", "directory to write <thread>.md files into")
	_ = fs.Parse(args)
	c := mustClient()
	ctx := context.Background()
	ids := fs.Args()
	if len(ids) == 0 {
		list, err := c.Threads(ctx)
		if err != nil {
			log.Fatal(err)
		}
		for _, t := range list {
			ids = append(ids, t.ID)
		}
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		log.Fatal(err)
	}
	for _, id := range ids {
		if !format.SafeThreadID(id) {
			log.Fatalf("refusing unsafe thread id %q: it would not name a file inside %s", id, *dir)
		}
	}
	for _, id := range ids {
		list, err := c.Thread(ctx, id)
		if err != nil {
			log.Fatal(err)
		}
		path := filepath.Join(*dir, id+".md")
		if err := os.WriteFile(path, []byte(format.ThreadMarkdown(list)), 0o644); err != nil {
			log.Fatal(err)
		}
		fmt.Println(path)
	}
}

// connect returns the client and settings for the current project, starting
// the local server if this project uses one.
func connect() (*client.Client, config.Config) {
	c, cfg, err := localserver.Connect(format.ProjectDir())
	if err != nil {
		log.Fatal(err)
	}
	return c, cfg
}

func mustClient() *client.Client {
	c, _ := connect()
	return c
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
