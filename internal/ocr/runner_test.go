package ocr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/turning4th/codex-gitea/internal/model"
)

func TestReviewConvertsCommentsAndResolvesAbsentPriorFinding(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ocr-stub.sh")
	script := `#!/bin/sh
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--output" ]; then out="$arg"; fi
  prev="$arg"
done
cat > "$out" <<'JSON'
{"status":"success","session_id":"session-1","message":"完成分组审查","comments":[{"path":"b.go","content":"存在并发竞态","start_line":12,"end_line":12,"category":"bug","severity":"high"}],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"a.go"},{"path":"b.go"}],"completed":[{"path":"a.go"},{"path":"b.go"}],"reused":[],"failed":[],"waived":[]}}}
JSON
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	worktree := t.TempDir()
	old := model.StoredFinding{Finding: model.Finding{Path: "a.go", Line: 4, Title: "旧问题", Severity: model.SeverityMedium}, Fingerprint: "codex:old"}
	runner := New(Options{Binary: bin, Model: "test-model", BaseURL: "https://relay.example/v1", APIKey: "secret", CodexHome: t.TempDir(), Timeout: time.Minute})
	result, err := runner.Review(context.Background(), model.CodexInput{Worktree: worktree, BaseRef: "main", PriorFindings: []model.StoredFinding{old}})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if result.SessionID != "ocr:session-1" {
		t.Fatalf("session = %q", result.SessionID)
	}
	if len(result.Findings) != 1 || result.Findings[0].Path != "b.go" || result.Findings[0].Severity != model.SeverityHigh {
		t.Fatalf("findings = %+v", result.Findings)
	}
	if len(result.ResolvedFingerprints) != 1 || result.ResolvedFingerprints[0] != "codex:old" {
		t.Fatalf("resolved = %+v", result.ResolvedFingerprints)
	}
	if !strings.Contains(result.Summary, "完成分组审查") {
		t.Fatalf("summary = %q", result.Summary)
	}
}

func TestReviewMarksPartialCoverageInSummary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ocr-stub.sh")
	script := `#!/bin/sh
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--output" ]; then out="$arg"; fi
  prev="$arg"
done
cat > "$out" <<'JSON'
{"status":"success","comments":[],"manifest":{"terminal_state":"partial","coverage":{"selected":[{"path":"a.go"},{"path":"b.go"}],"completed":[{"path":"a.go"}],"reused":[],"failed":[{"path":"b.go"}],"waived":[]}}}
JSON
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := New(Options{Binary: bin, Model: "test-model", BaseURL: "https://relay.example/v1", APIKey: "secret", Timeout: time.Minute})
	result, err := runner.Review(context.Background(), model.CodexInput{Worktree: t.TempDir(), BaseRef: "main"})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if !strings.Contains(result.Summary, "仅完成部分文件审查") {
		t.Fatalf("summary = %q", result.Summary)
	}
}

func TestStatusUsesConfiguredBinaryAndEndpoint(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ocr-stub")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := New(Options{Binary: bin, Model: "test-model", BaseURL: "https://relay.example/v1", APIKey: "secret"})
	status, err := runner.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !strings.Contains(status, "已安装") {
		t.Fatalf("status = %q", status)
	}
}
