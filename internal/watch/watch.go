// Package watch runs headless: it waits for handoffs and launches a
// non-interactive Claude Code run (claude -p) in the repo for each one.
package watch

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/dsandor/handoff/internal/client"
	"github.com/dsandor/handoff/internal/mcp"
	"github.com/dsandor/handoff/internal/store"
)

// Options configure the watcher.
type Options struct {
	Dir     string   // repo to run in
	Command []string // e.g. ["claude", "-p", "--permission-mode", "acceptEdits"]
	Once    bool     // handle one handoff then exit
}

// Run loops until ctx ends.
func Run(ctx context.Context, c *client.Client, o Options) error {
	me, err := c.WhoAmI(ctx)
	if err != nil {
		return err
	}
	log.Printf("watching as %q in %s; command: %v", me, o.Dir, o.Command)
	for ctx.Err() == nil {
		list, err := c.Inbox(ctx, store.StatusPending, 5*time.Minute)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("inbox: %v (retrying in 10s)", err)
			time.Sleep(10 * time.Second)
			continue
		}
		if len(list) == 0 {
			continue
		}
		h := list[0]
		prompt, err := mcp.Receive(ctx, c, h, len(list)-1)
		if err != nil {
			log.Printf("receive %s: %v", h.ID, err)
			continue
		}
		switch h.Kind {
		case store.KindDone:
			log.Printf("thread %s closed by %s: %s", h.Thread, h.From, h.Title)
			if o.Once {
				return nil
			}
			continue
		case store.KindNeedsHuman:
			fmt.Fprintf(os.Stdout, "\a\n=== %s needs a human ===\n%s\n\n", h.From, h.Body)
			if o.Once {
				return nil
			}
			continue
		}

		log.Printf("running agent for %s (%s)", h.ID, h.Title)
		args := append(append([]string{}, o.Command[1:]...), prompt)
		cmd := exec.CommandContext(ctx, o.Command[0], args...)
		cmd.Dir = o.Dir
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "HANDOFF_ID="+h.ID, "HANDOFF_THREAD="+h.Thread, "HANDOFF_AUTOPILOT=0")
		if err := cmd.Run(); err != nil {
			log.Printf("agent run for %s failed: %v", h.ID, err)
		}
		// If the agent neither replied nor handed the work on to another
		// agent, tell the sender rather than leaving them hanging.
		if cur, err := c.Get(ctx, h.ID); err == nil && cur.Status == store.StatusClaimed && !mcp.MovedOn(c, cur) {
			_, err := c.Send(ctx, store.Handoff{
				To: h.From, ReplyTo: h.ID, Kind: store.KindNeedsHuman,
				Title: "No reply produced for: " + h.Title,
				Body:  fmt.Sprintf("The headless agent run on %s's side finished without sending a reply to %s. A human should check the run log.", me, h.ID),
			})
			if err != nil {
				log.Printf("could not notify peer: %v", err)
			}
		}
		if o.Once {
			return nil
		}
	}
	return nil
}
