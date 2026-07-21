package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// defaultServer is used when neither --server nor PROSPECT_SERVER is set.
const defaultServer = "http://127.0.0.1:8420"

// APIError is returned by every Client method for a non-2xx response. It
// carries the status code so callers can special-case auth failures, and a
// Message decoded from the API's {"error": "..."} body when present (the
// raw body otherwise) — never a request body, so credentials submitted to
// `scans start` can never round-trip into an error message.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	return fmt.Sprintf("%s %s: %d %s: %s", e.Method, e.Path, e.StatusCode, http.StatusText(e.StatusCode), msg)
}

// Client is a minimal HTTP client for the prospectd REST API
// (internal/api/router.go). It sends the bearer token (if any) on every
// request and never logs or otherwise surfaces it.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient builds a Client against server (scheme://host[:port], no
// trailing slash required). token is sent as "Authorization: Bearer
// <token>" on every request when non-empty. A nil httpClient gets a
// default with a 30s timeout.
func NewClient(server, token string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(server, "/"),
		token:   token,
		http:    httpClient,
	}
}

// do sends an API request and, on a 2xx response, decodes the body into
// respBody (when non-nil and the body is non-empty). reqBody, when
// non-nil, is JSON-encoded as the request body. Non-2xx responses are
// returned as *APIError; transport/encode/decode failures are returned
// wrapped with context but are not *APIError (callers can distinguish
// "the API rejected this" from "we couldn't talk to the API").
func (c *Client) do(ctx context.Context, method, path string, reqBody, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encoding request body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, c.baseURL+path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		var er errorResponse
		if json.Unmarshal(data, &er) == nil && er.Error != "" {
			msg = er.Error
		}
		return &APIError{Method: method, Path: path, StatusCode: resp.StatusCode, Message: msg}
	}

	if respBody != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, respBody); err != nil {
			return fmt.Errorf("decoding response body: %w", err)
		}
	}
	return nil
}

// Healthz calls GET /healthz.
func (c *Client) Healthz(ctx context.Context) (HealthzResponse, error) {
	var out HealthzResponse
	err := c.do(ctx, http.MethodGet, "/healthz", nil, &out)
	return out, err
}

// Version calls GET /version.
func (c *Client) Version(ctx context.Context) (VersionResponse, error) {
	var out VersionResponse
	err := c.do(ctx, http.MethodGet, "/version", nil, &out)
	return out, err
}

// ListHosts calls GET /api/v1/hosts.
func (c *Client) ListHosts(ctx context.Context) ([]Host, error) {
	var out []Host
	err := c.do(ctx, http.MethodGet, "/api/v1/hosts", nil, &out)
	return out, err
}

// GetHost calls GET /api/v1/hosts/{id}.
func (c *Client) GetHost(ctx context.Context, id string) (Host, error) {
	var out Host
	err := c.do(ctx, http.MethodGet, "/api/v1/hosts/"+id, nil, &out)
	return out, err
}

// ListHostSnapshots calls GET /api/v1/hosts/{id}/snapshots.
func (c *Client) ListHostSnapshots(ctx context.Context, id string) ([]Snapshot, error) {
	var out []Snapshot
	err := c.do(ctx, http.MethodGet, "/api/v1/hosts/"+id+"/snapshots", nil, &out)
	return out, err
}

// ListScans calls GET /api/v1/scans.
func (c *Client) ListScans(ctx context.Context) ([]Scan, error) {
	var out []Scan
	err := c.do(ctx, http.MethodGet, "/api/v1/scans", nil, &out)
	return out, err
}

// GetScan calls GET /api/v1/scans/{id}.
func (c *Client) GetScan(ctx context.Context, id string) (Scan, error) {
	var out Scan
	err := c.do(ctx, http.MethodGet, "/api/v1/scans/"+id, nil, &out)
	return out, err
}

// StartScan calls POST /api/v1/scans and returns the created scan (status
// "running"); it does not wait for the scan to finish.
func (c *Client) StartScan(ctx context.Context, targets []string, creds []Credential) (Scan, error) {
	var out Scan
	err := c.do(ctx, http.MethodPost, "/api/v1/scans", createScanRequest{Targets: targets, Credentials: creds}, &out)
	return out, err
}

// WaitForScan polls GetScan every interval until the scan reaches a
// terminal status (anything but "running"), ctx is done, or deadline
// elapses (zero deadline means no timeout beyond ctx). onPoll, if non-nil,
// is called after every poll with the latest scan.
func (c *Client) WaitForScan(ctx context.Context, id string, interval time.Duration, onPoll func(Scan)) (Scan, error) {
	for {
		scan, err := c.GetScan(ctx, id)
		if err != nil {
			return Scan{}, err
		}
		if onPoll != nil {
			onPoll(scan)
		}
		if scan.scanTerminal() {
			return scan, nil
		}

		select {
		case <-ctx.Done():
			return scan, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// ListProfiles calls GET /api/v1/profiles.
func (c *Client) ListProfiles(ctx context.Context) ([]Profile, error) {
	var out []Profile
	err := c.do(ctx, http.MethodGet, "/api/v1/profiles", nil, &out)
	return out, err
}

// CreateProfile calls POST /api/v1/profiles and returns the created profile.
func (c *Client) CreateProfile(ctx context.Context, p createProfileRequest) (Profile, error) {
	var out Profile
	err := c.do(ctx, http.MethodPost, "/api/v1/profiles", p, &out)
	return out, err
}

// ListRules calls GET /api/v1/rules.
func (c *Client) ListRules(ctx context.Context) ([]Rule, error) {
	var out []Rule
	err := c.do(ctx, http.MethodGet, "/api/v1/rules", nil, &out)
	return out, err
}

// CreateRule calls POST /api/v1/rules and returns the created rule.
func (c *Client) CreateRule(ctx context.Context, r createRuleRequest) (Rule, error) {
	var out Rule
	err := c.do(ctx, http.MethodPost, "/api/v1/rules", r, &out)
	return out, err
}

// DryRunRules calls POST /api/v1/rules/dry-run and returns the fleet-wide
// placement diff (no writes).
func (c *Client) DryRunRules(ctx context.Context) (DryRunResult, error) {
	var out DryRunResult
	err := c.do(ctx, http.MethodPost, "/api/v1/rules/dry-run", nil, &out)
	return out, err
}

// ListActions calls GET /api/v1/actions[?limit=N].
func (c *Client) ListActions(ctx context.Context, limit int) ([]Action, error) {
	path := "/api/v1/actions"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out []Action
	err := c.do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// ListHostActions calls GET /api/v1/hosts/{id}/actions.
func (c *Client) ListHostActions(ctx context.Context, hostID string) ([]Action, error) {
	var out []Action
	err := c.do(ctx, http.MethodGet, "/api/v1/hosts/"+hostID+"/actions", nil, &out)
	return out, err
}

// GetAction calls GET /api/v1/actions/{id}.
func (c *Client) GetAction(ctx context.Context, id string) (Action, error) {
	var out Action
	err := c.do(ctx, http.MethodGet, "/api/v1/actions/"+id, nil, &out)
	return out, err
}

// CreateHostAction calls POST /api/v1/hosts/{id}/actions — the explicit
// operator trigger that enqueues an inspect/provision/reprovision action for
// the server-side engine to claim (the engine builds and serves the boot ISO
// itself, so the operator never runs build-iso.sh or a side-channel HTTP
// server). actionType is "inspect", "provision", or "reprovision".
func (c *Client) CreateHostAction(ctx context.Context, hostID, actionType string) (Action, error) {
	var out Action
	err := c.do(ctx, http.MethodPost, "/api/v1/hosts/"+hostID+"/actions",
		map[string]string{"type": actionType}, &out)
	return out, err
}

// WaitForAction polls GetAction every interval until the action reaches a
// terminal status (succeeded or failed), ctx is done, or the deadline
// elapses. onPoll, if non-nil, is called after every poll with the latest
// action. Mirrors WaitForScan.
func (c *Client) WaitForAction(ctx context.Context, id string, interval time.Duration, onPoll func(Action)) (Action, error) {
	for {
		a, err := c.GetAction(ctx, id)
		if err != nil {
			return Action{}, err
		}
		if onPoll != nil {
			onPoll(a)
		}
		if a.actionTerminal() {
			return a, nil
		}
		select {
		case <-ctx.Done():
			return a, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// shortID returns the first 8 hex characters of a UUID for compact table
// display, matching the convention used by container/VM tooling.
func shortID(id uuid.UUID) string {
	s := id.String()
	if len(s) < 8 {
		return s
	}
	return s[:8]
}
