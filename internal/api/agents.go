package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
)

// ErrClusterNotFound is returned when no cluster in the workspace matches a name.
var ErrClusterNotFound error = &errs.Error{Kind: errs.NotFound, Code: "cluster_not_found", Err: errors.New("cluster not found")}

// ClusterSummary mirrors AgentClusterSummary from
// GET /api/v1/agents/clusters on platform-api.
type ClusterSummary struct {
	ClusterID       string  `json:"cluster_id"`
	Name            string  `json:"name"`
	DisplayName     *string `json:"display_name"`
	Status          string  `json:"status"`
	Environment     *string `json:"environment"`
	AgentID         *string `json:"agent_id"`
	AgentVersion    *string `json:"agent_version"`
	AgentStatus     *string `json:"agent_status"`
	LastSeenAt      *string `json:"last_seen_at"`
	LastHeartbeatAt *string `json:"last_heartbeat_at"`
	Connected       bool    `json:"connected"`
}

// AgentStatus is the CLI's stable view of a cluster and its agent.
// It is also the JSON shape printed by `cluster status --output json`.
type AgentStatus struct {
	ClusterID     string    `json:"cluster_id"`
	ClusterName   string    `json:"cluster_name"`
	DisplayName   string    `json:"display_name,omitempty"`
	ClusterStatus string    `json:"cluster_status"`
	Status        string    `json:"agent_status"` // "online" when the agent is connected
	Connected     bool      `json:"connected"`
	LastHeartbeat time.Time `json:"last_heartbeat,omitzero"`
	AgentVersion  string    `json:"agent_version,omitempty"`
	Environment   string    `json:"environment,omitempty"`
}

type listClustersResponse struct {
	Clusters []ClusterSummary `json:"clusters"`
}

// RemoveClusterResponse mirrors RemoveAgentClusterResponse.
type RemoveClusterResponse struct {
	ClusterID           string `json:"cluster_id"`
	Removed             bool   `json:"removed"`
	GatewayDisconnected bool   `json:"gateway_disconnected"`
}

// ListClusters returns every cluster in the token's active workspace.
func (c *Client) ListClusters(ctx context.Context) ([]AgentStatus, error) {
	var resp listClustersResponse
	if err := c.do(ctx, "GET", "/api/v1/agents/clusters", nil, &resp); err != nil {
		return nil, fmt.Errorf("listing clusters: %w", err)
	}
	out := make([]AgentStatus, 0, len(resp.Clusters))
	for _, cl := range resp.Clusters {
		out = append(out, cl.toStatus())
	}
	return out, nil
}

// GetAgentStatus finds a cluster by its name (the --name used at install time).
func (c *Client) GetAgentStatus(ctx context.Context, clusterName string) (*AgentStatus, error) {
	clusters, err := c.ListClusters(ctx)
	if err != nil {
		return nil, err
	}
	for i := range clusters {
		if clusters[i].ClusterName == clusterName {
			return &clusters[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrClusterNotFound, clusterName)
}

// DeregisterCluster removes a cluster from the platform by name and revokes
// its agent credentials. It does not touch anything inside Kubernetes.
func (c *Client) DeregisterCluster(ctx context.Context, clusterName string) (*RemoveClusterResponse, error) {
	cl, err := c.GetAgentStatus(ctx, clusterName)
	if err != nil {
		return nil, err
	}
	var resp RemoveClusterResponse
	path := "/api/v1/agents/clusters/" + url.PathEscape(cl.ClusterID)
	if err := c.do(ctx, "DELETE", path, nil, &resp); err != nil {
		return nil, fmt.Errorf("deregistering cluster %q: %w", clusterName, err)
	}
	return &resp, nil
}

func (s ClusterSummary) toStatus() AgentStatus {
	return AgentStatus{
		ClusterID:     s.ClusterID,
		ClusterName:   s.Name,
		DisplayName:   deref(s.DisplayName),
		ClusterStatus: s.Status,
		Status:        deref(s.AgentStatus),
		Connected:     s.Connected,
		LastHeartbeat: parseTime(deref(s.LastHeartbeatAt)),
		AgentVersion:  deref(s.AgentVersion),
		Environment:   deref(s.Environment),
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// parseTime accepts Python isoformat() output with or without a UTC offset.
// An unparseable value yields the zero time instead of failing the whole call.
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
