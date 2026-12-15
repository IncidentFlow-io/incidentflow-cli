package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"gopkg.in/yaml.v3"
)

// A profile is one IncidentFlow target: an API host and the credentials it
// issued. The "default" profile is ~/.incidentflow/config.yaml, the file every
// CLI version has used; others live in ~/.incidentflow/profiles/<name>.yaml
// with the same format. Nothing is migrated, so an older CLI keeps working.

const (
	DefaultProfile = "default"
	// EnvCustom marks a profile with its own API URL.
	EnvCustom = "custom"

	profileEnvVar  = "INCIDENTFLOW_PROFILE"
	apiTokenEnvVar = "INCIDENTFLOW_API_TOKEN"
)

var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// flagProfile is the --profile value of this invocation.
var flagProfile string

// SelectProfile applies --profile to this invocation only.
func SelectProfile(name string) error {
	if name != "" {
		if err := ValidateProfileName(name); err != nil {
			return err
		}
	}
	flagProfile = name
	return nil
}

func ValidateProfileName(name string) error {
	if !profileName.MatchString(name) {
		return errs.Usage("invalid profile name %q: use letters, digits, '.', '_' and '-'", name)
	}
	return nil
}

// ActiveProfile resolves the profile: --profile, then INCIDENTFLOW_PROFILE,
// then the one saved by `profile use`, then "default". explicit is true for
// the first two: the caller named the target for this command.
func ActiveProfile() (name string, explicit bool, err error) {
	if flagProfile != "" {
		return flagProfile, true, nil
	}
	if v := strings.TrimSpace(os.Getenv(profileEnvVar)); v != "" {
		if err := ValidateProfileName(v); err != nil {
			return "", false, err
		}
		return v, true, nil
	}
	name, err = savedProfile()
	return name, false, err
}

func savedProfile() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, "current-profile"))
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultProfile, nil
	}
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(b))
	if name == "" {
		return DefaultProfile, nil
	}
	return name, ValidateProfileName(name)
}

// ProfilePath is the file holding a profile.
func ProfilePath(name string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if name == DefaultProfile {
		return filepath.Join(dir, "config.yaml"), nil
	}
	if err := ValidateProfileName(name); err != nil {
		return "", err
	}
	return filepath.Join(dir, "profiles", name+".yaml"), nil
}

// ProfileExists reports whether a profile is saved. "default" always exists.
func ProfileExists(name string) bool {
	if name == DefaultProfile {
		return true
	}
	path, err := ProfilePath(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

func errProfileNotFound(name string) error {
	return errs.New(errs.NotFound, "profile_not_found",
		"profile %q does not exist. Run:\n  incidentflow profile list\n  incidentflow profile add %s --env <env>", name, name)
}

// Profiles lists saved profile names, "default" first.
func Profiles() ([]string, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, "profiles"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".yaml")
		if ok && !e.IsDir() && profileName.MatchString(name) && name != DefaultProfile {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return append([]string{DefaultProfile}, names...), nil
}

// UseProfile saves the profile used when none is named.
func UseProfile(name string) error {
	if err := ValidateProfileName(name); err != nil {
		return err
	}
	if !ProfileExists(name) {
		return errProfileNotFound(name)
	}
	dir, err := Dir()
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "current-profile"), []byte(name+"\n"))
}

// RemoveProfile deletes a profile file and its stored credentials.
func RemoveProfile(name string) error {
	if name == DefaultProfile {
		return errs.Usage("the default profile cannot be removed; use `incidentflow logout` to clear its credentials")
	}
	if err := ValidateProfileName(name); err != nil {
		return err
	}
	if !ProfileExists(name) {
		return errProfileNotFound(name)
	}
	saved, err := savedProfile()
	if err != nil {
		return err
	}
	if saved == name {
		if err := UseProfile(DefaultProfile); err != nil {
			return err
		}
	}
	path, err := ProfilePath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_ = os.Remove(path + ".lock")
	return nil
}

// NewProfile returns an empty, unsaved configuration for a profile.
func NewProfile(name string, e EnvConfig, env string) *Config {
	return &Config{Env: env, AppURL: e.AppURL, APIURL: e.APIURL, profile: name}
}

// ReadProfile reads a profile file as saved, ignoring environment variables.
func ReadProfile(name string) (*Config, error) {
	path, err := ProfilePath(name)
	if err != nil {
		return nil, err
	}
	cfg := &Config{profile: name}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if name != DefaultProfile {
			return nil, errProfileNotFound(name)
		}
	case err != nil:
		return nil, err
	default:
		if err := yaml.Unmarshal(b, cfg); err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
		cfg.profile = name
	}
	cfg.backfill()
	output.RegisterSecret(cfg.Token)
	output.RegisterSecret(cfg.RefreshToken)
	return cfg, nil
}

// Profile is the name of the profile this configuration belongs to.
func (c *Config) Profile() string {
	if c.profile == "" {
		return DefaultProfile
	}
	return c.profile
}

// lockTimeout is longer than one refresh request, so a waiting process
// normally sees the winner's new tokens instead of giving up.
var (
	lockTimeout  = 20 * time.Second
	lockInterval = 25 * time.Millisecond
)

// lockProfile serializes writers of one profile across processes. Other
// profiles have their own lock, and readers never wait: files are replaced
// atomically.
func lockProfile(ctx context.Context, name string) (func(), error) {
	path, err := ProfilePath(name)
	if err != nil {
		return nil, err
	}
	if err := secureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockTimeout)
	for {
		release, ok, err := tryLock(path + ".lock")
		if err != nil {
			return nil, fmt.Errorf("locking profile %q: %w", name, err)
		}
		if ok {
			return release, nil
		}
		if time.Now().After(deadline) {
			return nil, errs.New(errs.Timeout, "profile_lock_timeout",
				"another incidentflow process has been updating profile %q for more than %s; try again", name, lockTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockInterval):
		}
	}
}

// RotateFunc exchanges a refresh token for a new pair on the server.
type RotateFunc func(ctx context.Context, refreshToken string) (access, refresh string, err error)

// Rotate replaces an access token the server rejected. Refresh tokens are
// single-use, so only one process may spend one: the profile is locked and
// re-read first, and if another process already rotated the pair, its tokens
// are used without a request.
//
// Once the lock is held the exchange ignores cancellation: stopping between
// the server's rotation and the save would lose the session.
func (c *Config) Rotate(ctx context.Context, staleAccess string, rotate RotateFunc) error {
	release, err := lockProfile(ctx, c.Profile())
	if err != nil {
		return err
	}
	defer release()

	stored, err := ReadProfile(c.Profile())
	if err != nil {
		return err
	}
	if os.Getenv("INCIDENTFLOW_REFRESH_TOKEN") != "" {
		// The caller manages this session; the profile file is not its store.
		access, refresh, err := rotate(context.WithoutCancel(ctx), c.RefreshToken)
		if err != nil {
			return err
		}
		output.RegisterSecret(access)
		output.RegisterSecret(refresh)
		c.Token, c.RefreshToken = access, refresh
		return nil
	}
	if stored.RefreshToken == "" || !SameOrigin(stored.boundURL(), c.APIURL) {
		return errs.New(errs.Unauthenticated, "not_logged_in", "the stored session is gone")
	}
	if stored.Token != "" && stored.Token != staleAccess {
		c.Token, c.RefreshToken = stored.Token, stored.RefreshToken
		return nil
	}
	access, refresh, err := rotate(context.WithoutCancel(ctx), stored.RefreshToken)
	if err != nil {
		return err
	}
	output.RegisterSecret(access)
	output.RegisterSecret(refresh)
	stored.Token, stored.RefreshToken = access, refresh
	// save only what the file had: environment overrides stay out of it.
	if err := stored.save(); err != nil {
		return fmt.Errorf("saving refreshed credentials: %w", err)
	}
	c.Token, c.RefreshToken = access, refresh
	return nil
}
