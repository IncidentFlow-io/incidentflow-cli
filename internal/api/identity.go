package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
)

// Identity is who the server says the credentials belong to.
type Identity struct {
	AuthType string `json:"auth_type"` // session, oauth or api_key
	User     struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"user"`
	Workspace *struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"workspace"`
	Role   string   `json:"role"`
	Scopes []string `json:"scopes"` // nil for a session
}

// Identity reads GET /api/v1/me, which accepts sessions and API keys. Servers
// older than API 1.1 do not have it; there only a session can be identified.
func (c *Client) Identity(ctx context.Context) (*Identity, error) {
	resp, err := c.Get(ctx, "/api/v1/me", nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return c.legacyIdentity(ctx)
	}
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(resp.Body, &id); err != nil {
		return nil, invalidResponse(resp, err)
	}
	if id.User.Email == "" {
		return nil, invalidResponse(resp, errors.New("no user"))
	}
	return &id, nil
}

func (c *Client) legacyIdentity(ctx context.Context) (*Identity, error) {
	who, err := c.WhoAmI(ctx)
	if err != nil {
		if errs.KindOf(err) == errs.Unauthenticated {
			return nil, errs.New(errs.Unauthenticated, "api_key_not_verifiable",
				"the server rejected the credentials, or it is too old to verify API keys: %w", err)
		}
		return nil, err
	}
	id := &Identity{AuthType: "session"}
	id.User.ID, id.User.Email, id.User.Name = who.UserID, who.Email, who.Name
	return id, nil
}
