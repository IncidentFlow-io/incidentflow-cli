package api

import "github.com/incidentflow/incidentflow-cli/internal/config"

// NewClientFromConfig builds a client from the saved config. For browser
// logins it also enables refresh, persisting the rotated tokens to disk.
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
		c.WithRefresh(cfg.RefreshToken, func(t TokenPair) error {
			cfg.SetCredentials(t.AccessToken, t.RefreshToken, cfg.Workspace)
			return config.Save(cfg)
		})
	}
	return c, nil
}
