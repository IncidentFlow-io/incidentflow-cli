package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// APIError is a non-2xx response from platform-api.
// platform-api errors have the shape {"code", "message", "request_id"}.
type APIError struct {
	StatusCode int    `json:"status"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message"`
	RequestID  string `json:"request_id,omitempty"`
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("API error %d", e.StatusCode)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.RequestID != "" {
		msg += " [request_id " + e.RequestID + "]"
	}
	return msg
}

// IsCode reports whether err is an APIError with the given code.
func IsCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// RefreshFunc is called after the client rotates its session tokens,
// so the caller can persist the new pair.
type RefreshFunc func(TokenPair) error

type Client struct {
	baseURL    string
	workspace  string
	httpClient *http.Client

	mu           sync.Mutex
	token        string
	refreshToken string
	onRefresh    RefreshFunc
}

// Transport is the RoundTripper every Client uses; nil means
// http.DefaultTransport. Tests replace it to see where requests go.
var Transport http.RoundTripper

// ErrCrossOriginRedirect is returned when the server redirects to another
// scheme, host or port. The CLI never follows such a redirect: Go would
// re-send the request body (device codes, refresh tokens) to the new host,
// and for subdomains also the Authorization header.
var ErrCrossOriginRedirect = errors.New("refusing to follow a redirect to a different host")

func NewClient(baseURL, token, workspace string) *Client {
	return &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		token:     token,
		workspace: workspace,
		httpClient: &http.Client{
			Timeout:       30 * time.Second,
			Transport:     Transport,
			CheckRedirect: sameOriginRedirects,
		},
	}
}

func sameOriginRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("stopped after 5 redirects")
	}
	orig := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
		return fmt.Errorf("%w: %s -> %s://%s", ErrCrossOriginRedirect, orig.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// WithRefresh enables one automatic refresh-and-retry when a request gets 401.
// onRefresh receives the rotated pair; refresh tokens are single-use on the
// server, so failing to persist them means the next run must log in again.
func (c *Client) WithRefresh(refreshToken string, onRefresh RefreshFunc) *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshToken = refreshToken
	c.onRefresh = onRefresh
	return c
}

func (c *Client) currentToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}

	err := c.send(ctx, method, path, payload, out)

	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized && c.canRefresh() {
		if rerr := c.Refresh(ctx); rerr != nil {
			return fmt.Errorf("%w\n\nSession expired and could not be refreshed (%v). Run:\n  incidentflow login", err, rerr)
		}
		return c.send(ctx, method, path, payload, out)
	}
	return err
}

func (c *Client) canRefresh() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshToken != ""
}

// Refresh rotates the session via POST /api/v1/auth/refresh.
func (c *Client) Refresh(ctx context.Context) error {
	c.mu.Lock()
	refresh := c.refreshToken
	onRefresh := c.onRefresh
	c.mu.Unlock()

	if refresh == "" {
		return errors.New("no refresh token stored")
	}

	payload, err := json.Marshal(map[string]string{"refresh_token": refresh})
	if err != nil {
		return err
	}

	var resp struct {
		Tokens TokenPair `json:"tokens"`
	}
	if err := c.sendWithToken(ctx, "POST", "/api/v1/auth/refresh", payload, &resp, ""); err != nil {
		return err
	}
	if resp.Tokens.AccessToken == "" {
		return errors.New("refresh response has no access token")
	}

	c.mu.Lock()
	c.token = resp.Tokens.AccessToken
	c.refreshToken = resp.Tokens.RefreshToken
	c.mu.Unlock()

	if onRefresh != nil {
		if err := onRefresh(resp.Tokens); err != nil {
			return fmt.Errorf("saving refreshed credentials: %w", err)
		}
	}
	return nil
}

func (c *Client) send(ctx context.Context, method, path string, payload []byte, out any) error {
	return c.sendWithToken(ctx, method, path, payload, out, c.currentToken())
}

func (c *Client) sendWithToken(ctx context.Context, method, path string, payload []byte, out any, token string) error {
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "incidentflow-cli")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode >= 400 {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		var raw struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Error     string `json:"error"`
			Detail    any    `json:"detail"`
			RequestID string `json:"request_id"`
		}
		if json.Unmarshal(respBody, &raw) == nil {
			apiErr.Code = raw.Code
			apiErr.Message = raw.Message
			apiErr.RequestID = raw.RequestID
			if apiErr.Message == "" {
				apiErr.Message = raw.Error
			}
			if apiErr.Message == "" {
				if s, ok := raw.Detail.(string); ok {
					apiErr.Message = s
				}
			}
		}
		if apiErr.Message == "" {
			apiErr.Message = string(respBody)
		}
		if apiErr.RequestID == "" {
			apiErr.RequestID = resp.Header.Get("X-Request-ID")
		}
		return apiErr
	}

	if out != nil && len(respBody) > 0 {
		return json.Unmarshal(respBody, out)
	}

	return nil
}

// JSONFields exposes the structured error for `--output json`.
func (e *APIError) JSONFields() map[string]any {
	f := map[string]any{"status": e.StatusCode}
	if e.Code != "" {
		f["code"] = e.Code
	}
	if e.RequestID != "" {
		f["request_id"] = e.RequestID
	}
	return f
}
