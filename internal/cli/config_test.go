package cli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConfigPathFollowsXDGAndAppData(t *testing.T) {
	home := func() (string, error) { return "/home/ada", nil }

	cases := []struct {
		name string
		env  map[string]string
		goos string
		want string
	}{
		{name: "linux default", goos: "linux", want: filepath.Join("/home/ada", ".config", "tailcove", "config.json")},
		{name: "macOS uses ~/.config too", goos: "darwin", want: filepath.Join("/home/ada", ".config", "tailcove", "config.json")},
		{name: "XDG_CONFIG_HOME", goos: "linux", env: map[string]string{"XDG_CONFIG_HOME": "/xdg"}, want: filepath.Join("/xdg", "tailcove", "config.json")},
		{name: "a relative XDG_CONFIG_HOME is ignored", goos: "linux", env: map[string]string{"XDG_CONFIG_HOME": "rel"}, want: filepath.Join("/home/ada", ".config", "tailcove", "config.json")},
		{name: "windows AppData", goos: "windows", env: map[string]string{"APPDATA": "/appdata"}, want: filepath.Join("/appdata", "tailcove", "config.json")},
		{name: "windows without AppData", goos: "windows", want: filepath.Join("/home/ada", "AppData", "Roaming", "tailcove", "config.json")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := configPath(func(key string) string { return tc.env[key] }, tc.goos, home)
			if err != nil || got != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
		})
	}

	if _, err := configPath(func(string) string { return "" }, "linux", func() (string, error) { return "", errors.New("no home") }); err == nil {
		t.Fatal("no home and no XDG_CONFIG_HOME must be an error")
	}
}

func TestConfigIsSavedForItsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "tailcove", "config.json")

	// A file someone made by hand, readable by everyone, is replaced by a private one.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(`{"token":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	want := Config{API: "https://tailcove.dev/api/v1", Token: "secret", Team: &Named{ID: "team_1", Name: "Acme"}, User: &Named{ID: "usr_1", Name: "Ada"}}
	if err := saveConfig(path, want); err != nil {
		t.Fatal(err)
	}

	got, err := loadConfig(path)
	if err != nil || got.Token != "secret" || got.Team.Name != "Acme" || got.User.ID != "usr_1" || got.API != want.API {
		t.Fatalf("read back %+v (%v)", got, err)
	}

	if runtime.GOOS != "windows" {
		info, _ := os.Stat(path)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("the config is %o, not 600", info.Mode().Perm())
		}
	}

	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("a temporary file was left behind: %v", entries)
	}
}

func TestConfigThatIsMissingOrBroken(t *testing.T) {
	dir := t.TempDir()

	if cfg, err := loadConfig(filepath.Join(dir, "none.json")); err != nil || cfg.Token != "" {
		t.Fatalf("a missing file is an empty config: %+v %v", cfg, err)
	}

	broken := filepath.Join(dir, "broken.json")
	_ = os.WriteFile(broken, []byte("{nope"), 0o600)

	if _, err := loadConfig(broken); err == nil || !strings.Contains(err.Error(), "tailcove login") {
		t.Fatalf("a broken file must say how to recover: %v", err)
	}
}
