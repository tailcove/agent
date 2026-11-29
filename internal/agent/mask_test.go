package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailcove/agent/internal/config"
)

var on = true

// runAndWrite starts an agent on one log file, appends lines to it and returns
// what the API received once it has them all. The file's directory looks like
// a secret on purpose: the file name is the agent's own field, never masked.
func runAndWrite(t *testing.T, cfg config.Config, lines string, want int) ([]map[string]any, string) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "password=keep")
	logPath := filepath.Join(dir, "app.log")

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	received := &recorder{}
	server := httptest.NewServer(received.handler(0))
	defer server.Close()

	cfg.Logs = []config.LogSource{{Path: logPath}}
	cfg.Metrics = config.Metrics{Enabled: &off}
	cfg.Heartbeat = config.Heartbeat{Enabled: &off}

	agent, _ := newAgent(t, server, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		agent.Run(ctx)
		close(done)
	}()

	time.Sleep(400 * time.Millisecond)

	handle, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = handle.WriteString(lines)
	_ = handle.Close()

	received.waitFor(t, "the lines", func() bool { return len(received.logs) >= want })
	cancel()
	<-done

	return received.logs, logPath
}

const secretLines = "login ok password=hunter2 user=ada\n" +
	`{"message":"charge Authorization: Bearer abc.def","card":{"customer_ssn":"123-45-6789","token":"tok_1"},"has_password":true}` + "\n"

func TestSecretsAreMaskedBeforeTheyLeaveTheHost(t *testing.T) {
	for _, enabled := range []*bool{nil, &on} {
		logs, logPath := runAndWrite(t, config.Config{MaskSecrets: enabled, SecretKeys: []string{"customer_ssn"}}, secretLines, 2)

		if logs[0]["message"] != "login ok password=[redacted] user=ada" || logs[0]["host"] != "web-1" {
			t.Errorf("plain line sent as %v", logs[0])
		}

		if file := logs[0]["context"].(map[string]any)["file"]; file != logPath {
			t.Errorf("the agent's own file field was changed to %v", file)
		}

		structured := logs[1]
		card, _ := structured["card"].(map[string]any)

		if structured["message"] != "charge Authorization: [redacted]" || card["customer_ssn"] != "[redacted]" || card["token"] != "[redacted]" || structured["has_password"] != true || structured["host"] != "web-1" {
			t.Errorf("JSON line sent as %v", structured)
		}
	}
}

func TestSecretMaskingCanBeSwitchedOff(t *testing.T) {
	logs, _ := runAndWrite(t, config.Config{MaskSecrets: &off, SecretKeys: []string{"customer_ssn"}}, secretLines, 2)

	if logs[0]["message"] != "login ok password=hunter2 user=ada" {
		t.Errorf("plain line sent as %v", logs[0])
	}

	if card, _ := logs[1]["card"].(map[string]any); card["customer_ssn"] != "123-45-6789" || card["token"] != "tok_1" {
		t.Errorf("JSON line sent as %v", logs[1])
	}
}

func TestJournaldEntriesAreMaskedToo(t *testing.T) {
	path, _ := fakeJournalctl(t, journalLine("c1", "connecting with DB_PASSWORD=hunter2 and key AKIAIOSFODNN7EXAMPLE", "6"), "")

	recorded := newTokenRecorder()
	server := httptest.NewServer(recorded)
	defer server.Close()

	run := startAgent(t, server, config.Config{Journald: config.Journald{Enabled: true, Path: path, MinPriority: "debug"}}, "")
	defer run.stop()

	waitUntil(t, "the entry", func() bool { return recorded.count("main-token") >= 1 })

	if got := messages(recorded); len(got) != 1 || got[0] != "connecting with DB_PASSWORD=[redacted] and key [key]" {
		t.Errorf("messages %v", got)
	}
}
