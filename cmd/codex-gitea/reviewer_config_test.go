package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/turning4th/codex-gitea/internal/config"
	"github.com/turning4th/codex-gitea/internal/model"
)

// Exercise the service's actual reviewer wiring, including the child process
// environment. The production default cc-switch provider has no Base URL.
func TestNativeReviewUsesConsoleEndpointInCCSwitchMode(t *testing.T) {
	for _, tc := range []struct {
		name, consoleURL, providerConfig, wantURL string
	}{
		{"console endpoint with empty provider", "https://console.example/v1", "", "https://console.example/v1"},
		{"console endpoint takes precedence", "https://console.example/v1", "base_url = \"https://provider.example/v1\"", "https://console.example/v1"},
		{"provider endpoint fallback", "", "base_url = \"https://provider.example/v1\"", "https://provider.example/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			db, err := sql.Open("sqlite", filepath.Join(dir, "cc-switch.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE providers(id TEXT, app_type TEXT, is_current INTEGER, name TEXT, settings_config TEXT)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO providers VALUES('default','codex',1,'Default',json_object('config',?))`, tc.providerConfig); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "codex-stub.sh")
			log := filepath.Join(dir, "endpoint.log")
			script := `#!/bin/sh
cat >/dev/null
{
 cat "$CODEX_HOME/config.toml"
 printf '%s\n' "$CODEX_API_KEY" "$@"
} > "$NATIVE_CONFIG_TEST_LOG"
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then out="$arg"; fi
  prev="$arg"
done
printf '%s\n' '{"summary":"review completed","findings":[],"overall_severity":"none","resolved_fingerprints":[]}' > "$out"
printf '%s\n' '{"type":"thread.started","thread_id":"native-thread"}' '{"type":"turn.completed"}'
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cc := filepath.Join(dir, "cc-switch")
			if err := os.WriteFile(cc, []byte("#!/bin/sh\necho 'ID: default'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CODEX_BIN", bin)
			t.Setenv("NATIVE_CONFIG_TEST_LOG", log)
			cfg := &config.Config{CodexAuthMode: config.AuthModeCCSwitch, CodexBaseURL: tc.consoleURL, CodexAPIKey: "test-settings-key", Model: "test-model", CCSwitchConfigDir: dir, CodexHome: dir, Timeout: time.Minute}
			reviewers := buildReviewers(cfg)
			if len(reviewers) != 1 {
				t.Fatalf("reviewers = %d", len(reviewers))
			}
			if _, err := reviewers[0].Review(context.Background(), model.CodexInput{Worktree: dir, BaseRef: "main"}); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{tc.wantURL, "test-settings-key", "test-model", "exec", "--output-schema"} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("child configuration missing %q: %s", want, raw)
				}
			}
		})
	}
}
