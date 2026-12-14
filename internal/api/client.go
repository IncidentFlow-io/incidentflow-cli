package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

// APIError is a non-2xx response from platform-api.
// platform-api errors have the shape {"code", "message", "request_id"}.
type APIError struct {
	StatusCode int    `json:"status"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message"`
	RequestID  string `json:"request_id,omitempty"`
	// RetryAfter is the server's Retry-After, zero when absent.
	RetryAfter time.Duration `json:"-"`
	// Details is the server's reviewed, client-safe context.
	Details any `json:"-"`
}

// ErrorKind classifies the response. Codes win over the status where one
// status covers several situations.
func (e *APIError) ErrorKind() errs.Kind {
	switch e.Code {
	case "dependency_timeout":
		return errs.Timeout
	case "billing_remediation_required", "entitlements_unavailable", "seat_limit", "plan_limit_exceeded":
		return errs.PlanLimit
	}
	switch {
	case e.StatusCode == 400 || e.StatusCode == 422 || e.StatusCode == 413:
		return errs.InvalidArgument
	case e.StatusCode == 401:
		return errs.Unauthenticated
	case e.StatusCode == 402:
		return errs.PlanLimit
	case e.StatusCode == 403:
		return errs.PermissionDenied
	case e.StatusCode == 404 || e.StatusCode == 410:
		return errs.NotFound
	case e.StatusCode == 409 || e.StatusCode == 412:
		return errs.Conflict
	case e.StatusCode == 429:
		return errs.RateLimited
	case e.StatusCode == 504:
		return errs.Timeout
	case e.StatusCode == 503 && dependencyDown(e.Code):
		return errs.IntegrationUnavailable
	case e.StatusCode >= 500:
		return errs.Upstream
	}
	return errs.General
}

// dependencyDown recognizes "<dependency>_unavailable". The platform's own
// stores are not integrations of the customer.
func dependencyDown(code string) bool {
	name, ok := strings.CutSuffix(code, "_unavailable")
	return ok && name != "postgres" && name != "redis" && name != "database"
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("API error %d", e.StatusCode)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if fields := e.invalidFields(); fields != "" {
		msg += " (" + fields + ")"
	}
	if e.RequestID != "" {
		msg += " [request_id " + e.RequestID + "]"
	}
	return msg
}

// invalidFields names the parameters a validation error is about.
func (e *APIError) invalidFields() string {
	details, _ := e.Details.(map[string]any)
	items, _ := details["errors"].([]any)
	var names []string
	for _, item := range items {
		m, _ := item.(map[string]any)
		location, _ := m["location"].([]any)
		if len(location) < 2 {
			continue
		}
		parts := make([]string, 0, len(location)-1)
		for _, p := range location[1:] { // the first part is "body" or "query"
			parts = append(parts, fmt.Sprint(p))
		}
		names = append(names, strings.Join(parts, "."))
	}
	return strings.Join(names, ", ")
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
	// rotate, when set, replaces the plain refresh with one coordinated
	// between processes (see NewClientFromConfig).
	rotate func(ctx context.Context, staleAccess string) (TokenPair, error)
}

// DefaultTimeout bounds one HTTP request; --timeout bounds the whole command.
const DefaultTimeout = 30 * time.Second

// UserAgent is sent with every request.
var UserAgent = "incidentflow-cli"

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
			Timeout:       DefaultTimeout,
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

	resp, err := c.authorized(ctx, method, path, payload)
	if err != nil {
		return err
	}
	return resp.decode(out)
}

// Response is a successful answer with its body untouched.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func (r *Response) decode(out any) error {
	if out == nil || len(r.Body) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.Body, out); err != nil {
		return invalidResponse(r, err)
	}
	return nil
}

func invalidResponse(r *Response, err error) error {
	return errs.New(errs.Upstream, "invalid_response",
		"the server answered %d with something that is not the expected JSON (%w) [request_id %s]",
		r.StatusCode, err, r.Header.Get("X-Request-ID"))
}

// Get fetches path and returns the JSON body as the server wrote it.
func (c *Client) Get(ctx context.Context, path string, query url.Values) (*Response, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	resp, err := c.authorized(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if len(resp.Body) > 0 && !json.Valid(resp.Body) {
		return nil, invalidResponse(resp, errors.New("malformed document"))
	}
	return resp, nil
}

// Send performs a write. It is never retried: the platform gives no
// idempotency guarantee for these operations.
func (c *Client) Send(ctx context.Context, method, path string, body any) (*Response, error) {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = b
	}
	return c.authorized(ctx, method, path, payload)
}

// authorized sends a request and, on 401, refreshes the session once.
func (c *Client) authorized(ctx context.Context, method, path string, payload []byte) (*Response, error) {
	token := c.currentToken()
	resp, err := c.withRetry(ctx, method, path, payload, token)

	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized && c.canRefresh() {
		if rerr := c.refreshStale(ctx, token); rerr != nil {
			if k := errs.KindOf(rerr); k == errs.Interrupted || k == errs.Timeout || k == errs.Network {
				return nil, fmt.Errorf("refreshing the session: %w", rerr)
			}
			return nil, fmt.Errorf("%w\n\nSession expired and could not be refreshed (%v). Run:\n  incidentflow login", err, rerr)
		}
		return c.withRetry(ctx, method, path, payload, c.currentToken())
	}
	return resp, err
}

func (c *Client) canRefresh() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshToken != "" || c.rotate != nil
}

// refreshStale replaces the access token that was just rejected.
func (c *Client) refreshStale(ctx context.Context, stale string) error {
	c.mu.Lock()
	rotate, current := c.rotate, c.token
	c.mu.Unlock()
	if current != stale {
		return nil // another goroutine of this process already did it
	}
	if rotate == nil {
		return c.Refresh(ctx)
	}
	pair, err := rotate(ctx, stale)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.token, c.refreshToken = pair.AccessToken, pair.RefreshToken
	c.mu.Unlock()
	return nil
}

const maxRetries = 2

// Overridden in tests.
var (
	retryBase = 300 * time.Millisecond
	// maxRetryWait: a longer Retry-After is reported to the caller instead of
	// silently blocking a script.
	maxRetryWait = 10 * time.Second
)

// withRetry repeats GET requests that failed for a transient reason.
func (c *Client) withRetry(ctx context.Context, method, path string, payload []byte, token string) (*Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.roundTrip(ctx, method, path, payload, token)
		if err == nil || method != http.MethodGet || attempt >= maxRetries || !transient(err) {
			return resp, err
		}
		wait := retryBase << attempt
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
			if apiErr.RetryAfter > maxRetryWait {
				return nil, err
			}
			wait = apiErr.RetryAfter
		}
		// Parallel processes fail together and get the same Retry-After; jitter
		// keeps them from coming back at the same moment.
		wait += rand.N(wait/2 + 1)
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
			return nil, err
		}
		output.Debug("http_retry", fmt.Sprintf("retrying %s %s in %s: %v", method, pathOnly(path), wait.Round(time.Millisecond), err),
			output.Fields{"attempt": attempt + 1, "wait_ms": wait.Milliseconds()})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func transient(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 429, 502, 503, 504:
			return true
		}
		return false
	}
	return errs.KindOf(err) == errs.Network
}

// pathOnly drops the query: search text may be sensitive.
func pathOnly(path string) string {
	p, _, _ := strings.Cut(path, "?")
	return p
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
	raw, err := c.roundTrip(ctx, "POST", "/api/v1/auth/refresh", payload, "")
	if err != nil {
		return err
	}
	if err := raw.decode(&resp); err != nil {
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

// maxResponse is a safety limit, far above any bounded API answer.
const maxResponse = 64 << 20

// roundTrip performs exactly one HTTP request.
func (c *Client) roundTrip(ctx context.Context, method, path string, payload []byte, token string) (*Response, error) {
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent)

	start := time.Now()

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, requestError("request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, requestError("reading response", err)
	}
	if len(respBody) > maxResponse {
		return nil, errs.New(errs.Upstream, "response_too_large", "the response is larger than %d MiB; narrow the query", maxResponse>>20)
	}
	output.Debug("http_request", fmt.Sprintf("%s %s -> %d in %s, %d bytes, request_id %s", method, pathOnly(path), resp.StatusCode,
		time.Since(start).Round(time.Millisecond), len(respBody), resp.Header.Get("X-Request-ID")),
		output.Fields{"method": method, "path": pathOnly(path), "status": resp.StatusCode, "duration_ms": time.Since(start).Milliseconds(),
			"response_bytes": len(respBody), "request_id": resp.Header.Get("X-Request-ID")})

	if resp.StatusCode >= 400 {
		apiErr := &APIError{StatusCode: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
		var raw struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Error     string `json:"error"`
			Detail    any    `json:"detail"`
			RequestID string `json:"request_id"`
			Details   any    `json:"details"`
		}
		if json.Unmarshal(respBody, &raw) == nil {
			apiErr.Code = raw.Code
			apiErr.Message = raw.Message
			apiErr.RequestID = raw.RequestID
			apiErr.Details = raw.Details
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
			apiErr.Message = plainBody(resp, respBody)
		}
		if apiErr.RequestID == "" {
			apiErr.RequestID = resp.Header.Get("X-Request-ID")
		}
		return nil, apiErr
	}
	return &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: respBody}, nil
}

// requestError separates cancellation and timeouts from network failures.
func requestError(what string, err error) error {
	err = fmt.Errorf("%s: %w", what, err)
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, ErrCrossOriginRedirect):
		return err
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return errs.Wrap(errs.Timeout, "request_timeout", err)
	}
	return errs.Wrap(errs.Network, "network_error", err)
}

// retryAfter parses Retry-After as seconds or an HTTP date.
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// plainBody keeps a proxy's HTML error page out of the message.
func plainBody(resp *http.Response, body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" || strings.HasPrefix(text, "<") {
		return http.StatusText(resp.StatusCode)
	}
	if r := []rune(text); len(r) > 500 {
		return string(r[:500]) + "…"
	}
	return text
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
	if e.RetryAfter > 0 {
		f["retry_after"] = int(e.RetryAfter.Round(time.Second) / time.Second)
	}
	if e.Details != nil {
		f["details"] = e.Details
	}
	return f
}
