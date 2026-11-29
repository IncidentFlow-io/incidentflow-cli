package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const clustersJSON = `{"clusters":[
 {"cluster_id":"cl_a","name":"prod","display_name":"Prod","status":"active",
  "agent_status":"online","agent_version":"v0.2.0",
  "last_heartbeat_at":"2026-11-29T10:00:00.123456+00:00","connected":true},
 {"cluster_id":"cl_b","name":"dev","status":"pending","agent_status":null,
  "last_heartbeat_at":"2026-11-29T10:00:00","connected":false}
]}`

func TestListClustersUsesAgentsRoute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/agents/clusters" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(clustersJSON))
	}))
	defer srv.Close()

	got, err := NewClient(srv.URL, "tok", "ws").ListClusters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d clusters", len(got))
	}
	if got[0].ClusterID != "cl_a" || !got[0].Connected || got[0].Status != "online" || got[0].LastHeartbeat.IsZero() {
		t.Errorf("unexpected first cluster: %+v", got[0])
	}
	// Naive timestamps must not break the list.
	if got[1].Status != "" || got[1].LastHeartbeat.IsZero() {
		t.Errorf("unexpected second cluster: %+v", got[1])
	}
}

func TestDeregisterResolvesClusterID(t *testing.T) {
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/agents/clusters":
			_, _ = w.Write([]byte(clustersJSON))
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/api/v1/agents/clusters/"):
			deleted = strings.TrimPrefix(r.URL.Path, "/api/v1/agents/clusters/")
			_, _ = w.Write([]byte(`{"cluster_id":"cl_a","removed":true,"gateway_disconnected":true}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	resp, err := NewClient(srv.URL, "tok", "ws").DeregisterCluster(context.Background(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	if deleted != "cl_a" || !resp.Removed {
		t.Errorf("deleted=%q resp=%+v", deleted, resp)
	}
}

func TestDeregisterUnknownCluster(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(clustersJSON))
	}))
	defer srv.Close()

	_, err := NewClient(srv.URL, "tok", "ws").DeregisterCluster(context.Background(), "missing")
	if !errors.Is(err, ErrClusterNotFound) {
		t.Fatalf("expected ErrClusterNotFound, got %v", err)
	}
}

func TestRefreshOn401AndPersist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refresh_token"] != "old-refresh" || r.Header.Get("Authorization") != "" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"tokens":{"access_token":"new-access","refresh_token":"new-refresh","expires_in":900,"refresh_expires_in":86400}}`))
		case "/api/v1/agents/clusters":
			if r.Header.Get("Authorization") != "Bearer new-access" {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"code":"token_expired","message":"expired","request_id":"req_1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"clusters":[]}`))
		}
	}))
	defer srv.Close()

	var saved TokenPair
	c := NewClient(srv.URL, "old-access", "ws").WithRefresh("old-refresh", func(t TokenPair) error {
		saved = t
		return nil
	})
	if _, err := c.ListClusters(context.Background()); err != nil {
		t.Fatalf("expected success after refresh, got %v", err)
	}
	if saved.AccessToken != "new-access" || saved.RefreshToken != "new-refresh" {
		t.Errorf("rotated tokens not persisted: %+v", saved)
	}
}

func TestAPIErrorFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"code":"device_code_denied","message":"Device authorization was denied","request_id":"req_9"}`))
	}))
	defer srv.Close()

	_, err := NewClient(srv.URL, "", "").DevicePoll(context.Background(), "dc")
	if !IsCode(err, "device_code_denied") {
		t.Fatalf("expected device_code_denied, got %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RequestID != "req_9" || apiErr.StatusCode != 403 {
		t.Errorf("unexpected error: %#v", err)
	}
}
