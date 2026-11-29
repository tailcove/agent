package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func host() (string, error) { return "web-1", nil }

func TestLoadFillsDefaults(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")

	cfg, err := Load(write(t, `{"token":"abc","logs":[{"path":"/var/log/app.log"}]}`), host)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Endpoint != DefaultEndpoint || cfg.Host != "web-1" || cfg.Metrics.IntervalSeconds != 30 || !cfg.MetricsEnabled() || cfg.StateFile != DefaultStateFile {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestEnvironmentOverridesTheFile(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "from-env")
	t.Setenv("TAILCOVE_HOST", "db-2")
	t.Setenv("TAILCOVE_LOG_PATHS", "/a.log, /b/*.log")
	t.Setenv("TAILCOVE_METRICS", "false")

	cfg, err := Load(write(t, `{"token":"abc","host":"x","logs":[{"path":"/file.log"}]}`), host)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Token != "from-env" || cfg.Host != "db-2" || len(cfg.Logs) != 2 || cfg.Logs[1].Path != "/b/*.log" || cfg.MetricsEnabled() {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestFlagsThatSwitchThingsOffAreParsedStrictly(t *testing.T) {
	for _, bad := range []string{"no", "off", "disabled", "ture", "2", "yes"} {
		t.Setenv("TAILCOVE_TOKEN", "abc")
		t.Setenv("TAILCOVE_METRICS", bad)

		if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), "TAILCOVE_METRICS") {
			t.Errorf("TAILCOVE_METRICS=%q should be refused, got %v", bad, err)
		}
	}

	for value, want := range map[string]bool{"true": true, "TRUE": true, "1": true, "false": false, "0": false} {
		got, err := ParseBool(value)
		if err != nil || got != want {
			t.Errorf("ParseBool(%q) = %v, %v", value, got, err)
		}
	}
}

func TestValidation(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_METRICS", "")

	cases := map[string]string{
		"no token":                  `{"logs":[{"path":"/a"}]}`,
		"plain http to a real host": `{"token":"t","endpoint":"http://ingest.example.com","logs":[{"path":"/a"}]}`,
		"not a url":                 `{"token":"t","endpoint":"ingest.example.com","logs":[{"path":"/a"}]}`,
		"interval too short":        `{"token":"t","metrics":{"interval_seconds":5},"logs":[{"path":"/a"}]}`,
		"empty path":                `{"token":"t","logs":[{"path":" "}]}`,
		"nothing to do":             `{"token":"t","metrics":{"enabled":false}}`,
		"unknown field":             `{"token":"t","tokn":"typo","logs":[{"path":"/a"}]}`,
	}

	for name, body := range cases {
		if _, err := Load(write(t, body), host); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestPlainHTTPIsAllowedOnLoopbackAndWhenAccepted(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")

	for _, body := range []string{
		`{"token":"t","endpoint":"http://localhost:8080","logs":[{"path":"/a"}]}`,
		`{"token":"t","endpoint":"http://ingest.internal","insecure":true,"logs":[{"path":"/a"}]}`,
	} {
		if _, err := Load(write(t, body), host); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestLoadProbeNeedsAProbeToken(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")

	if _, err := LoadProbe(write(t, `{"token":"abc"}`), host); err == nil || !strings.Contains(err.Error(), "tcp_") {
		t.Fatalf("a source token must not start a probe, got %v", err)
	}

	cfg, err := LoadProbe(write(t, `{"token":"tcp_abc"}`), host)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Endpoint != DefaultEndpoint {
		t.Fatalf("endpoint = %q", cfg.Endpoint)
	}
}

func TestLoadProbeNeedsNoLogsOrMetrics(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_METRICS", "false")

	if _, err := LoadProbe(write(t, `{"token":"tcp_abc"}`), host); err != nil {
		t.Fatalf("probe mode has nothing to follow: %v", err)
	}
}

func TestLoadProbeRefusesAPlainHTTPEndpoint(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")

	if _, err := LoadProbe(write(t, `{"token":"tcp_abc","endpoint":"http://tailcove.example"}`), host); err == nil {
		t.Fatal("plain http to a remote host must be refused")
	}
}

func TestKubernetesDefaults(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("NODE_NAME", "node-7")

	cfg, err := Load(write(t, `{"kubernetes":{"enabled":true}}`), host)
	if err != nil {
		t.Fatal(err)
	}

	k := cfg.Kubernetes
	if k.NodeName != "node-7" || k.PodsDir != DefaultPodsDir || k.Host != "pod" || !k.APIEnabled() || !k.MetricsEnabled() || len(k.Labels) != len(DefaultKubernetesLabels) {
		t.Fatalf("unexpected defaults: %+v", k)
	}
}

func TestKubernetesCanBeTheOnlyThingConfigured(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("TAILCOVE_METRICS", "false")
	t.Setenv("TAILCOVE_KUBERNETES", "true")
	t.Setenv("NODE_NAME", "n")

	if _, err := Load("", host); err != nil {
		t.Fatal(err)
	}
}

func TestKubernetesSettingsAreValidated(t *testing.T) {
	cases := map[string]string{
		`{"kubernetes":{"enabled":true,"host":"cluster"}}`:                             "host",
		`{"kubernetes":{"enabled":true,"labels":["bad key"]}}`:                         "label key",
		`{"kubernetes":{"enabled":true,"routes":[{"token":"t"}]}}`:                     "matches everything",
		`{"kubernetes":{"enabled":true,"routes":[{"namespace":"a","token":"t t"}]}}`:   "token",
		`{"kubernetes":{"enabled":true,"metrics":{"interval_seconds":1}}}`:             "interval_seconds",
		`{"kubernetes":{"enabled":true,"multiline":{"mode":"pattern"}}}`:               "pattern",
		`{"kubernetes":{"enabled":true,"multiline":{"mode":"pattern","pattern":"("}}}`: "multiline pattern",
		`{"kubernetes":{"enabled":true,"multiline":{"mode":"sometimes"}}}`:             "multiline mode",
		`{"kubernetes":{"enabled":true,"metrics":{"max_series":-1}}}`:                  "max_series",
	}

	for body, want := range cases {
		t.Setenv("TAILCOVE_TOKEN", "abc")
		t.Setenv("NODE_NAME", "n")

		if _, err := Load(write(t, body), host); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error containing %q, got %v", body, want, err)
		}
	}
}

func TestKubernetesFlagsAreParsedStrictly(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("NODE_NAME", "n")
	t.Setenv("TAILCOVE_KUBERNETES", "yes")

	if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), "TAILCOVE_KUBERNETES") {
		t.Fatalf("got %v", err)
	}
}

func TestKubernetesEnvironmentLists(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("NODE_NAME", "n")
	t.Setenv("TAILCOVE_KUBERNETES", "true")
	t.Setenv("TAILCOVE_K8S_EXCLUDE_NAMESPACES", "kube-system, monitoring")
	t.Setenv("TAILCOVE_K8S_HOST", "label:app")

	cfg, err := Load("", host)
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Kubernetes.ExcludeNamespaces) != 2 || cfg.Kubernetes.ExcludeNamespaces[1] != "monitoring" || cfg.Kubernetes.Host != "label:app" {
		t.Fatalf("unexpected: %+v", cfg.Kubernetes)
	}
}

func TestJournaldAndDockerAreOffByDefaultAndHaveDefaults(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")

	cfg, err := Load(write(t, `{"journald":{"enabled":true},"docker":{"enabled":true}}`), host)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Journald.Path != "journalctl" || cfg.Journald.MinPriority != "debug" || cfg.Docker.Socket != DefaultDockerSocket || cfg.Docker.Host != "container" || cfg.Docker.MaxContainers != DefaultDockerMaxContainers {
		t.Fatalf("unexpected defaults: %+v %+v", cfg.Journald, cfg.Docker)
	}

	plain, err := Load(write(t, `{"logs":[{"path":"/a.log"}]}`), host)
	if err != nil || plain.Journald.Enabled || plain.Docker.Enabled {
		t.Fatalf("should be off: %+v %v", plain, err)
	}
}

func TestJournaldOrDockerCanBeTheOnlyThingConfigured(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("TAILCOVE_METRICS", "false")

	for _, name := range []string{"TAILCOVE_JOURNALD", "TAILCOVE_DOCKER"} {
		t.Setenv("TAILCOVE_JOURNALD", "")
		t.Setenv("TAILCOVE_DOCKER", "")
		t.Setenv(name, "true")

		if _, err := Load("", host); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestJournaldAndDockerSettingsAreValidated(t *testing.T) {
	cases := map[string]string{
		`{"journald":{"enabled":true,"min_priority":"loud"}}`:          "min_priority",
		`{"journald":{"enabled":true,"units":["--root=/x"]}}`:          "unit",
		`{"journald":{"enabled":true,"units":["a b"]}}`:                "unit",
		`{"journald":{"enabled":true,"path":"bin/journalctl"}}`:        "path",
		`{"journald":{"enabled":true,"directory":"relative"}}`:         "directory",
		`{"docker":{"enabled":true,"socket":"docker.sock"}}`:           "socket",
		`{"docker":{"enabled":true,"host":"cluster"}}`:                 "host",
		`{"docker":{"enabled":true,"labels":["bad key"]}}`:             "label key",
		`{"docker":{"enabled":true,"max_containers":100000}}`:          "max_containers",
		`{"docker":{"enabled":true,"multiline":{"mode":"sometimes"}}}`: "multiline mode",
	}

	for body, want := range cases {
		t.Setenv("TAILCOVE_TOKEN", "abc")

		if _, err := Load(write(t, body), host); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error containing %q, got %v", body, want, err)
		}
	}

	// What is not enabled is not checked.
	if _, err := Load(write(t, `{"logs":[{"path":"/a"}],"docker":{"socket":"relative"},"journald":{"min_priority":"loud"}}`), host); err != nil {
		t.Errorf("disabled settings were validated: %v", err)
	}
}

func TestJournaldAndDockerEnvironment(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("TAILCOVE_JOURNALD", "1")
	t.Setenv("TAILCOVE_JOURNALD_UNITS", "nginx.service, sshd*")
	t.Setenv("TAILCOVE_JOURNALD_MIN_PRIORITY", "warning")
	t.Setenv("TAILCOVE_DOCKER", "true")
	t.Setenv("TAILCOVE_DOCKER_SOCKET", "/run/podman/podman.sock")
	t.Setenv("TAILCOVE_DOCKER_EXCLUDE", "tailcove-agent, *-canary")
	t.Setenv("TAILCOVE_DOCKER_HOST", "service")

	cfg, err := Load("", host)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.Journald.Enabled || len(cfg.Journald.Units) != 2 || cfg.Journald.Units[1] != "sshd*" || cfg.Journald.MinPriority != "warning" {
		t.Errorf("journald %+v", cfg.Journald)
	}

	if !cfg.Docker.Enabled || cfg.Docker.Socket != "/run/podman/podman.sock" || len(cfg.Docker.Exclude) != 2 || cfg.Docker.Host != "service" {
		t.Errorf("docker %+v", cfg.Docker)
	}
}

func TestJournaldAndDockerFlagsAreParsedStrictly(t *testing.T) {
	for _, name := range []string{"TAILCOVE_JOURNALD", "TAILCOVE_DOCKER", "TAILCOVE_DOCKER_FROM_BEGINNING"} {
		t.Setenv("TAILCOVE_TOKEN", "abc")
		t.Setenv(name, "yes")

		if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=yes should be refused, got %v", name, err)
		}

		t.Setenv(name, "")
	}
}

func TestTheHeartbeatIsOnByDefaultEveryThirtySeconds(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_HEARTBEAT", "")
	t.Setenv("TAILCOVE_HEARTBEAT_INTERVAL", "")

	cfg, err := Load(write(t, `{"token":"abc","logs":[{"path":"/var/log/app.log"}]}`), host)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.HeartbeatEnabled() || cfg.Heartbeat.IntervalSeconds != 30 {
		t.Fatalf("unexpected heartbeat defaults: %+v", cfg.Heartbeat)
	}
}

func TestTheHeartbeatCanBeSwitchedOffOrSlowedByFileOrEnvironment(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_HEARTBEAT", "")
	t.Setenv("TAILCOVE_HEARTBEAT_INTERVAL", "")

	file, err := Load(write(t, `{"token":"abc","logs":[{"path":"/a.log"}],"heartbeat":{"enabled":false,"interval_seconds":60}}`), host)
	if err != nil || file.HeartbeatEnabled() || file.Heartbeat.IntervalSeconds != 60 {
		t.Fatalf("file: %+v %v", file.Heartbeat, err)
	}

	t.Setenv("TAILCOVE_HEARTBEAT", "true")
	t.Setenv("TAILCOVE_HEARTBEAT_INTERVAL", "20")

	env, err := Load(write(t, `{"token":"abc","logs":[{"path":"/a.log"}],"heartbeat":{"enabled":false}}`), host)
	if err != nil || !env.HeartbeatEnabled() || env.Heartbeat.IntervalSeconds != 20 {
		t.Fatalf("environment: %+v %v", env.Heartbeat, err)
	}
}

func TestTheHeartbeatSettingsAreValidatedStrictly(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")

	for _, bad := range []string{"no", "off", "ture", "2"} {
		t.Setenv("TAILCOVE_HEARTBEAT", bad)

		if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), "TAILCOVE_HEARTBEAT") {
			t.Errorf("TAILCOVE_HEARTBEAT=%q should be refused, got %v", bad, err)
		}
	}

	t.Setenv("TAILCOVE_HEARTBEAT", "")
	t.Setenv("TAILCOVE_HEARTBEAT_INTERVAL", "soon")

	if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), "TAILCOVE_HEARTBEAT_INTERVAL") {
		t.Errorf("a non-number interval should be refused, got %v", err)
	}

	t.Setenv("TAILCOVE_HEARTBEAT_INTERVAL", "5")

	if _, err := Load(write(t, `{"logs":[{"path":"/a.log"}]}`), host); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Errorf("an interval under the minimum should be refused, got %v", err)
	}
}

func TestSecretMaskingIsOnByDefault(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_MASK_SECRETS", "")
	t.Setenv("TAILCOVE_SECRET_KEYS", "")

	cfg, err := Load(write(t, `{"token":"abc","logs":[{"path":"/a.log"}]}`), host)
	if err != nil || !cfg.MaskSecretsEnabled() || len(cfg.SecretKeys) != 0 {
		t.Fatalf("unexpected masking defaults: %v %v %v", cfg.MaskSecretsEnabled(), cfg.SecretKeys, err)
	}
}

func TestSecretMaskingIsSetByFileOrEnvironment(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_MASK_SECRETS", "")
	t.Setenv("TAILCOVE_SECRET_KEYS", "")

	file, err := Load(write(t, `{"token":"abc","logs":[{"path":"/a.log"}],"mask_secrets":false,"secret_keys":["customer_ssn","card-pin"]}`), host)
	if err != nil || file.MaskSecretsEnabled() || strings.Join(file.SecretKeys, ",") != "customer_ssn,card-pin" {
		t.Fatalf("file: %v %v %v", file.MaskSecretsEnabled(), file.SecretKeys, err)
	}

	t.Setenv("TAILCOVE_MASK_SECRETS", "true")
	t.Setenv("TAILCOVE_SECRET_KEYS", "order_note, iban")

	env, err := Load(write(t, `{"token":"abc","logs":[{"path":"/a.log"}],"mask_secrets":false,"secret_keys":["x"]}`), host)
	if err != nil || !env.MaskSecretsEnabled() || strings.Join(env.SecretKeys, ",") != "order_note,iban" {
		t.Fatalf("environment: %v %v %v", env.MaskSecretsEnabled(), env.SecretKeys, err)
	}
}

func TestSecretMaskingSettingsAreValidatedStrictly(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "abc")
	t.Setenv("TAILCOVE_SECRET_KEYS", "")

	for _, bad := range []string{"no", "off", "ture", "2"} {
		t.Setenv("TAILCOVE_MASK_SECRETS", bad)

		if _, err := Load("", host); err == nil || !strings.Contains(err.Error(), "TAILCOVE_MASK_SECRETS") {
			t.Errorf("TAILCOVE_MASK_SECRETS=%q should be refused, got %v", bad, err)
		}
	}

	t.Setenv("TAILCOVE_MASK_SECRETS", "")

	for _, bad := range []string{`" "`, `"-_."`, `"` + strings.Repeat("a", 65) + `"`} {
		if _, err := Load(write(t, `{"logs":[{"path":"/a.log"}],"secret_keys":[`+bad+`]}`), host); err == nil || !strings.Contains(err.Error(), "secret_keys") {
			t.Errorf("secret_keys [%s] should be refused, got %v", bad, err)
		}
	}
}

func TestTheExampleConfigurationLoads(t *testing.T) {
	t.Setenv("TAILCOVE_TOKEN", "")
	t.Setenv("TAILCOVE_MASK_SECRETS", "")
	t.Setenv("TAILCOVE_SECRET_KEYS", "")

	cfg, err := Load(filepath.Join("..", "..", "tailcove-agent.example.json"), host)
	if err != nil || !cfg.MaskSecretsEnabled() {
		t.Fatalf("the example does not load: %v", err)
	}
}
