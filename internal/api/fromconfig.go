package api

import (
	"context"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/config"
)

// refreshTimeout is shorter than the profile lock timeout, so a process
// waiting for the lock outlives the one holding it.
const refreshTimeout = 15 * time.Second

// NewClientFromConfig builds a client from the saved config. For browser
// logins it also enables refresh, coordinated with other CLI processes and
// persisted to disk (see config.Rotate).
//
// It refuses to build a client when the stored token was issued for a
// different API host than cfg.APIURL (see config.CheckTokenBinding), so a
// changed api_url or INCIDENTFLOW_API_URL never receives another
// environment's token.
func NewClientFromConfig(cfg *config.Config) (*Client, error) {
	if err := cfg.CheckTokenBinding(); err != nil {
		return nil, err
	}
	c := NewClient(cfg.APIURL, cfg.Token, cfg.Workspace)
	if cfg.RefreshToken != "" {
		c.rotate = func(ctx context.Context, stale string) (TokenPair, error) {
			err := cfg.Rotate(ctx, stale, func(ctx context.Context, refresh string) (string, string, error) {
				ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
				defer cancel()
				// A separate client: this one must not see a half-updated pair.
				one := NewClient(cfg.APIURL, "", cfg.Workspace).WithRefresh(refresh, nil)
				if err := one.Refresh(ctx); err != nil {
					return "", "", err
				}
				return one.token, one.refreshToken, nil
			})
			return TokenPair{AccessToken: cfg.Token, RefreshToken: cfg.RefreshToken}, err
		}
	}
	return c, nil
}
