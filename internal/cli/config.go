package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Config is what login saves: the API it logged in to, the token, and the team
// and user the token acts as.
type Config struct {
	API   string `json:"api,omitempty"`
	Token string `json:"token,omitempty"`
	Team  *Named `json:"team,omitempty"`
	User  *Named `json:"user,omitempty"`
	// Abilities are what the token may do. A login approved by someone whose
	// role is read-only gets the read abilities only.
	Abilities []string `json:"abilities,omitempty"`
}

// Named is a team or a user as the API names them.
type Named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// configPath is where the login is saved: $XDG_CONFIG_HOME/tailcove when that
// is set, %AppData%\tailcove on Windows, ~/.config/tailcove everywhere else
// (macOS included, where a command line tool is looked for there).
func configPath(getenv func(string) string, goos string, homeDir func() (string, error)) (string, error) {
	if dir := getenv("XDG_CONFIG_HOME"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "tailcove", "config.json"), nil
	}

	if goos == "windows" {
		if dir := getenv("APPDATA"); dir != "" {
			return filepath.Join(dir, "tailcove", "config.json"), nil
		}
	}

	home, err := homeDir()
	if err != nil || home == "" {
		return "", errors.New("can't find your home directory to keep the login in (set HOME or XDG_CONFIG_HOME)")
	}

	if goos == "windows" {
		return filepath.Join(home, "AppData", "Roaming", "tailcove", "config.json"), nil
	}

	return filepath.Join(home, ".config", "tailcove", "config.json"), nil
}

// loadConfig reads the saved login; a file that isn't there is an empty one.
func loadConfig(path string) (Config, error) {
	var cfg Config

	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}

	if err != nil {
		return cfg, fmt.Errorf("can't read %s: %v", path, err)
	}

	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("%s isn't valid JSON (%v); delete it and run tailcove login", path, err)
	}

	return cfg, nil
}

// saveConfig writes the login readable and writable by its owner only (0600,
// in a 0700 directory), through a temporary file so a crash never leaves half
// a file behind.
func saveConfig(path string, cfg Config) error {
	dir := filepath.Dir(path)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("can't create %s: %v", dir, err)
	}

	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	temp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return fmt.Errorf("can't write to %s: %v", dir, err)
	}

	name := temp.Name()
	defer os.Remove(name)

	if err := temp.Chmod(0o600); err != nil {
		temp.Close()

		return fmt.Errorf("can't protect %s: %v", name, err)
	}

	if _, err := temp.Write(append(encoded, '\n')); err != nil {
		temp.Close()

		return fmt.Errorf("can't write %s: %v", name, err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("can't write %s: %v", name, err)
	}

	// The renamed file keeps the temporary file's 0600, whatever the old one had.
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("can't save %s: %v", path, err)
	}

	return nil
}
