// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Profile is what the CLI remembers about one cluster: where it is, how to
// trust it, and the bearer token that "login" obtained. The password is never
// stored.
type Profile struct {
	URL        string `json:"url"`
	CAFile     string `json:"caFile,omitempty"`
	ServerName string `json:"serverName,omitempty"`
	Username   string `json:"username,omitempty"`
	Token      string `json:"token,omitempty"`
	ExpiresAt  string `json:"expiresAt,omitempty"`
}

// ConfigFile is the per-user file of the CLI.
type ConfigFile struct {
	Current  string             `json:"current,omitempty"`
	Profiles map[string]Profile `json:"profiles,omitempty"`
}

// DefaultProfile is the name used when none is chosen.
const DefaultProfile = "default"

// ConfigPath returns the path of the config file: the --config flag, then
// KINGRES_CONFIG, then <user config directory>/kingres/cli.json.
func ConfigPath(flagValue string, getenv func(string) string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if p := getenv("KINGRES_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", exitf(ExitFailure, "no user config directory (set KINGRES_CONFIG or use --config): %v", err)
	}
	return filepath.Join(dir, "kingres", "cli.json"), nil
}

// LoadConfig reads the file; a missing file is an empty configuration. On
// systems with Unix permissions a file that other users can read or write is
// refused, because it holds a token.
func LoadConfig(path string) (*ConfigFile, error) {
	cf := &ConfigFile{Profiles: map[string]Profile{}}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return cf, nil
	}
	if err != nil {
		return nil, exitf(ExitFailure, "config file: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, exitf(ExitFailure, "the config file %s has mode %04o: it holds a token, so it must be 0600 (chmod 600 %s)", path, st.Mode().Perm(), path)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the path of the config file is the operator's
	if err != nil {
		return nil, exitf(ExitFailure, "config file: %v", err)
	}
	if err := json.Unmarshal(b, cf); err != nil {
		return nil, exitf(ExitFailure, "config file %s is not valid: %v", path, err)
	}
	if cf.Profiles == nil {
		cf.Profiles = map[string]Profile{}
	}
	return cf, nil
}

// Save writes the file with mode 0600 through a temporary file in the same
// directory, so that the content is never readable by others, not even for a
// moment, and a crash leaves the old file.
func (c *ConfigFile) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return exitf(ExitFailure, "config directory: %v", err)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cli-*.tmp")
	if err != nil {
		return exitf(ExitFailure, "config file: %v", err)
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		cleanup()
		return exitf(ExitFailure, "config file: %v", err)
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		cleanup()
		return exitf(ExitFailure, "config file: %v", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return exitf(ExitFailure, "config file: %v", err)
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return exitf(ExitFailure, "config file: %v", err)
	}
	return nil
}

// ProfileName picks the profile: the flag, KINGRES_PROFILE, the file's
// current profile, then "default".
func (c *ConfigFile) ProfileName(flagValue string, getenv func(string) string) string {
	switch {
	case flagValue != "":
		return flagValue
	case getenv("KINGRES_PROFILE") != "":
		return getenv("KINGRES_PROFILE")
	case c.Current != "":
		return c.Current
	}
	return DefaultProfile
}

func (p Profile) String() string {
	return fmt.Sprintf("%s as %s", p.URL, p.Username)
}
