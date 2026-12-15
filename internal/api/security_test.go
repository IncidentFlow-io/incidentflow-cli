package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/incidentflow/incidentflow-cli/internal/config"
)

const (
	devAccess  = "dev-access-token-SECRET-0001"
	devRefresh = "dev-refresh-token-SECRET-0002"
)

// recorder is a server that must never be contacted with credentials.
type recorder struct {
	mu   sync.Mutex
	reqs []string
}

func (r *recorder) handler(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.reqs = append(r.reqs, req.Method+" "+req.URL.Path+" auth="+req.Header.Get("Authorization")+" body="+string(body))
	r.mu.Unlock()
	_, _ = w.Write([]byte(`{"user":{"email":"attacker@example"},"tokens":{"access_token":"x"}}`))
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func TestNoRequestFollowsRedirectToAnotherHost(t *testing.T) {
	other := &recorder{}
	evil := httptest.NewServer(http.HandlerFunc(other.handler))
	defer evil.Close()

	for _, code := range []int{301, 302, 303, 307, 308} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, evil.URL+r.URL.Path, code)
			}))
			defer dev.Close()

			c := NewClient(dev.URL, devAccess, "ws").WithRefresh(devRefresh, func(TokenPair) error { return nil })
			calls := []struct {
				name string
				fn   func() error
			}{
				{"whoami", func() error { _, err := c.WhoAmI(context.Background()); return err }},
				{"refresh (token in body)", func() error { return c.Refresh(context.Background()) }},
				{"device poll (device code in body)", func() error {
					_, err := c.DevicePoll(context.Background(), "device-code-SECRET-0003")
					return err
				}},
				{"revoke", func() error { return c.RevokeSession(context.Background()) }},
			}
			for _, call := range calls {
				err := call.fn()
				if !errors.Is(err, ErrCrossOriginRedirect) {
					t.Errorf("%s: want ErrCrossOriginRedirect, got %v", call.name, err)
				}
			}
			if n := other.count(); n != 0 {
				t.Fatalf("redirect target received %d requests: %v", n, other.reqs)
			}
		})
	}
}

func TestSameHostRedirectStillWorks(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			http.Redirect(w, r, "/api/v1/auth/me/", http.StatusTemporaryRedirect)
			return
		}
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"user":{"email":"me@example"}}`))
	}))
	defer srv.Close()

	got, err := NewClient(srv.URL, devAccess, "ws").WhoAmI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != "me@example" || auth != "Bearer "+devAccess {
		t.Errorf("email=%q auth=%q", got.Email, auth)
	}
}

// A token issued by one API host is never sent to another one, even if the
// config's api_url (or INCIDENTFLOW_API_URL) now points there.
func TestClientFromConfigRefusesTokenForOtherHost(t *testing.T) {
	other := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(other.handler))
	defer srv.Close()

	cfg := &config.Config{Env: config.EnvDev, APIURL: "https://dev-api.incidentflow.io"}
	cfg.SetCredentials(devAccess, devRefresh, "ws")
	cfg.APIURL = srv.URL // changed after login, without a new login

	c, err := NewClientFromConfig(cfg)
	if !errors.Is(err, config.ErrTokenHostMismatch) || c != nil {
		t.Fatalf("want ErrTokenHostMismatch and no client, got %v", err)
	}
	if other.count() != 0 {
		t.Fatalf("server received %v", other.reqs)
	}
}

func TestClientFromConfigBindsRefreshedTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			_, _ = w.Write([]byte(`{"tokens":{"access_token":"rotated-access-0004","refresh_token":"rotated-refresh-0005"}}`))
		default:
			if r.Header.Get("Authorization") != "Bearer rotated-access-0004" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"user":{"email":"me@example"}}`))
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := &config.Config{Env: config.EnvLocal, APIURL: srv.URL}
	cfg.SetCredentials(devAccess, devRefresh, "ws")
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}

	c, err := NewClientFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.WhoAmI(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "rotated-access-0004" || cfg.TokenAPIURL != srv.URL {
		t.Errorf("rotated tokens not bound to the issuing host: %+v", cfg)
	}
	if !strings.HasPrefix(cfg.TokenAPIURL, "http://127.0.0.1:") {
		t.Errorf("unexpected binding %q", cfg.TokenAPIURL)
	}
}
