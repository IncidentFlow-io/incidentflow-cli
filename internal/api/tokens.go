package api

import (
	"context"
	"encoding/json"
	"fmt"
)

type CreateTokenRequest struct {
	Name        string   `json:"name,omitempty"`
	ClusterName string   `json:"cluster_name,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Environment string   `json:"environment,omitempty"`
	Namespaces  []string `json:"namespaces,omitempty"`
}

type TokenItem struct {
	ID          string  `json:"id"`
	Prefix      string  `json:"prefix"`
	Status      string  `json:"status"`
	Name        *string `json:"name"`
	ClusterName *string `json:"cluster_name"`
	CreatedAt   string  `json:"created_at"`
}

type CreateTokenResponse struct {
	RegistrationToken string    `json:"registration_token"`
	TokenItem         TokenItem `json:"token_item"`
}

func (c *Client) CreateRegistrationToken(ctx context.Context, req CreateTokenRequest) (*CreateTokenResponse, error) {
	var resp CreateTokenResponse
	if err := c.do(ctx, "POST", "/api/v1/agents/registration-tokens", req, &resp); err != nil {
		return nil, fmt.Errorf("creating registration token: %w", err)
	}
	return &resp, nil
}

func (c *Client) RevokeRegistrationToken(ctx context.Context, tokenID string) error {
	path := fmt.Sprintf("/api/v1/agents/registration-tokens/%s", tokenID)
	return c.do(ctx, "DELETE", path, nil, nil)
}

// RegisteredAgent mirrors RegisterAgentResponse from POST /api/v1/agents/register.
type RegisteredAgent struct {
	AgentID    string `json:"agent_id"`
	ClusterID  string `json:"cluster_id"`
	AgentToken string `json:"agent_token"`
	GatewayURL string `json:"gateway_url"`
}

// RegisterAgent exchanges a one-time registration token for permanent agent
// credentials. The installer does this on the agent's behalf because the
// agent chart grants the agent read-only access to its credentials Secret.
// The call is authenticated by the registration token, not the user session.
func (c *Client) RegisterAgent(ctx context.Context, registrationToken, clusterName, agentVersion string) (*RegisteredAgent, error) {
	payload, err := json.Marshal(map[string]string{
		"registration_token": registrationToken,
		"cluster_name":       clusterName,
		"agent_version":      agentVersion,
	})
	if err != nil {
		return nil, err
	}
	var resp RegisteredAgent
	raw, err := c.roundTrip(ctx, "POST", "/api/v1/agents/register", payload, "")
	if err == nil {
		err = raw.decode(&resp)
	}
	if err != nil {
		return nil, fmt.Errorf("registering agent: %w", err)
	}
	if resp.AgentID == "" || resp.AgentToken == "" {
		return nil, fmt.Errorf("registering agent: response has no agent credentials")
	}
	return &resp, nil
}
