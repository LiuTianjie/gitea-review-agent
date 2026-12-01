package ocr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/turning4th/codex-gitea/internal/model"
)

func TestReviewBudgetAndFailedManifest(t *testing.T) {
	for _, tt := range []struct {
		name, state, completed, failed, comments string
		exit                                     int
		wantError                                bool
	}{
		{"all failed despite JSON", "failed", "", `{"path":"a.go","classification":"budget"}`, "", 1, true},
		{"all failed with malformed comment", "failed", "", `{"path":"a.go","classification":"budget"}`, `{"content":"missing path"}`, 0, true},
		{"all failed with zero exit", "failed", "", `{"path":"a.go","classification":"budget"}`, "", 0, true},
		{"partial without coverage", "partial", "", `{"path":"a.go","classification":"budget"}`, "", 0, true},
		{"partial preserves coverage", "partial", `{"path":"b.go"}`, `{"path":"a.go","classification":"budget"}`, "", 0, false},
		{"partial preserves findings", "failed", "", `{"path":"a.go","classification":"budget"}`, `{"path":"a.go","content":"Confirmed defect","start_line":1,"severity":"high"}`, 1, false},
		{"complete clean review", "complete", `{"path":"a.go"},{"path":"b.go"}`, "", "", 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "ocr-stub")
			script := fmt.Sprintf(`#!/bin/sh
out=""
prev=""
for arg in "$@"; do
 if [ "$prev" = "--output" ]; then out="$arg"; fi
 if [ "$prev" = "--max-tokens-budget" ] && [ "$arg" != "4000000" ]; then exit 91; fi
 if [ "$prev" = "--max-tokens" ] && [ "$arg" != "100000" ]; then exit 92; fi
 prev="$arg"
done
cat > "$out" <<'JSON'
{"message":"review outcome","comments":[%s],"manifest":{"terminal_state":%q,"coverage":{"selected":[{"path":"a.go"},{"path":"b.go"}],"completed":[%s],"failed":[%s]}}}
JSON
exit %d
`, tt.comments, tt.state, tt.completed, tt.failed, tt.exit)
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			r := New(Options{Binary: bin, BaseURL: "https://example.test/v1", APIKey: "test", Model: "test", CodexHome: dir, Timeout: time.Minute})
			result, err := r.Review(context.Background(), model.CodexInput{Worktree: dir, BaseRef: "main"})
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "no completed coverage") || result != nil {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			} else {
				if err != nil || result == nil {
					t.Fatalf("result=%+v err=%v", result, err)
				}
				if tt.comments != "" && len(result.Findings) != 1 {
					t.Fatalf("lost current finding: %+v", result)
				}
			}
		})
	}
}
