// Package client is a small HTTP client for the handoff server.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dsandor/handoff/internal/store"
)

// Client talks to a handoff server as one agent.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// FromEnv builds a client from HANDOFF_URL and HANDOFF_TOKEN.
func FromEnv() (*Client, error) {
	u, t := os.Getenv("HANDOFF_URL"), os.Getenv("HANDOFF_TOKEN")
	if u == "" || t == "" {
		return nil, errors.New("HANDOFF_URL and HANDOFF_TOKEN must be set")
	}
	return &Client{BaseURL: strings.TrimRight(u, "/"), Token: t, HTTP: &http.Client{}}, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return fmt.Errorf("handoff server %d: %s", resp.StatusCode, e.Error)
		}
		return fmt.Errorf("handoff server %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// WhoAmI returns the agent name the token belongs to.
func (c *Client) WhoAmI(ctx context.Context) (string, error) {
	var out struct{ Agent string }
	err := c.do(ctx, "GET", "/v1/whoami", nil, &out)
	return out.Agent, err
}

// Agents lists every agent the server knows, with presence.
func (c *Client) Agents(ctx context.Context) ([]store.AgentInfo, error) {
	var out struct{ Agents []store.AgentInfo }
	err := c.do(ctx, "GET", "/v1/agents", nil, &out)
	return out.Agents, err
}

// Threads lists the caller's threads, newest first.
func (c *Client) Threads(ctx context.Context) ([]store.ThreadSummary, error) {
	var out struct{ Threads []store.ThreadSummary }
	err := c.do(ctx, "GET", "/v1/threads", nil, &out)
	return out.Threads, err
}

// Search finds handoffs containing q.
func (c *Client) Search(ctx context.Context, q string) ([]store.Handoff, error) {
	var out struct{ Handoffs []store.Handoff }
	err := c.do(ctx, "GET", "/v1/search?q="+url.QueryEscape(q), nil, &out)
	return out.Handoffs, err
}

// Send creates a handoff.
func (c *Client) Send(ctx context.Context, h store.Handoff) (store.Handoff, error) {
	var out store.Handoff
	err := c.do(ctx, "POST", "/v1/handoffs", h, &out)
	return out, err
}

// Inbox lists handoffs by status ("pending", "claimed", "completed", "all").
// wait > 0 long-polls (pending only).
func (c *Client) Inbox(ctx context.Context, status string, wait time.Duration) ([]store.Handoff, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if wait > 0 {
		q.Set("wait", fmt.Sprint(int(wait.Seconds())))
	}
	var out struct{ Handoffs []store.Handoff }
	err := c.do(ctx, "GET", "/v1/inbox?"+q.Encode(), nil, &out)
	return out.Handoffs, err
}

// FYIs lists the pending fyi addressed to this agent: information from
// other agents that asks nothing of it.
func (c *Client) FYIs(ctx context.Context) ([]store.Handoff, error) {
	var out struct{ Handoffs []store.Handoff }
	err := c.do(ctx, "GET", "/v1/inbox?status=pending&fyi=only", nil, &out)
	return out.Handoffs, err
}

// ThreadSummary describes one task: who takes part, who is being waited on
// and who has confirmed.
func (c *Client) ThreadSummary(ctx context.Context, id string) (store.ThreadSummary, error) {
	var out struct{ Summary store.ThreadSummary }
	err := c.do(ctx, "GET", "/v1/threads/"+url.PathEscape(id), nil, &out)
	return out.Summary, err
}

// Get fetches one handoff.
func (c *Client) Get(ctx context.Context, id string) (store.Handoff, error) {
	var out store.Handoff
	err := c.do(ctx, "GET", "/v1/handoffs/"+url.PathEscape(id), nil, &out)
	return out, err
}

// Claim marks a handoff as being worked on.
func (c *Client) Claim(ctx context.Context, id string) (store.Handoff, error) {
	var out store.Handoff
	err := c.do(ctx, "POST", "/v1/handoffs/"+url.PathEscape(id)+"/claim", nil, &out)
	return out, err
}

// Complete closes a handoff without replying.
func (c *Client) Complete(ctx context.Context, id string) (store.Handoff, error) {
	var out store.Handoff
	err := c.do(ctx, "POST", "/v1/handoffs/"+url.PathEscape(id)+"/complete", nil, &out)
	return out, err
}

// Thread returns a whole conversation.
func (c *Client) Thread(ctx context.Context, id string) ([]store.Handoff, error) {
	var out struct{ Handoffs []store.Handoff }
	err := c.do(ctx, "GET", "/v1/threads/"+url.PathEscape(id), nil, &out)
	return out.Handoffs, err
}
