package ocr

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/turning4th/codex-gitea/internal/model"
)

// Exercise the adapter at the process boundary: the orchestrator retains a
// previous session and findings even as HEAD and review context change.
func TestReviewStartsFreshAfterPRUpdate(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.name", "OCR Test")
	git("config", "user.email", "ocr@example.invalid")
	commit := func(body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "a.go")
		git("commit", "-m", "change")
		return git("rev-parse", "HEAD")
	}
	commit("package a\n")
	bin := filepath.Join(t.TempDir(), "ocr")
	script := `#!/bin/sh
out=""; background=""; prev=""
for arg in "$@"; do
 if [ "$arg" = "--resume" ]; then echo 'resume rejected: reviewed input changed' >&2; exit 1; fi
 if [ "$prev" = "--output" ]; then out="$arg"; fi
 if [ "$prev" = "--background-file" ]; then background="$arg"; fi
 prev="$arg"
done
# History must still reach the new review through the background context.
grep -q 'previous issue a.go' "$background" || exit 2
head=$(git rev-parse HEAD)
printf '{"status":"success","session_id":"%s","comments":[],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"a.go"}],"completed":[{"path":"a.go"}]}}}' "$head" > "$out"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{Binary: bin, Model: "test", BaseURL: "https://example.invalid/v1", APIKey: "test", CodexHome: t.TempDir(), Timeout: time.Minute})
	old := model.StoredFinding{Finding: model.Finding{Path: "a.go", Line: 1, Title: "previous issue"}, Fingerprint: "codex:old"}
	in := model.CodexInput{Worktree: repo, BaseRef: "main", Note: "previous issue a.go", PriorFindings: []model.StoredFinding{old}}
	first, err := r.Review(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	head := commit("package a\nconst Fixed = true\n")
	for _, prior := range []string{first.SessionID, "legacy-codex-session", "  " + first.SessionID + "  "} {
		in.SessionID = prior
		in.Note += "\nPR updated; verify previous issue a.go is fixed."
		result, err := r.Review(context.Background(), in)
		if err != nil {
			t.Fatalf("review with prior %q: %v", prior, err)
		}
		if result.SessionID != "ocr:"+head || result.SessionID == first.SessionID {
			t.Fatalf("stale session: %q", result.SessionID)
		}
		if len(result.ResolvedFingerprints) != 1 || result.ResolvedFingerprints[0] != old.Fingerprint {
			t.Fatalf("lost finding reconciliation: %+v", result)
		}
	}
}

func TestReviewDoesNotPreserveStaleSessionWhenOutputHasNone(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ocr")
	script := `#!/bin/sh
prev=""
for arg in "$@"; do
 if [ "$arg" = "--resume" ]; then exit 1; fi
 if [ "$prev" = "--output" ]; then printf '{"status":"success","comments":[]}' > "$arg"; fi
 prev="$arg"
done
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{Binary: bin, Model: "test", BaseURL: "https://example.invalid/v1", APIKey: "test", CodexHome: t.TempDir(), Timeout: time.Minute})
	result, err := r.Review(context.Background(), model.CodexInput{Worktree: t.TempDir(), SessionID: "ocr:stale"})
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != "" {
		t.Fatalf("stale session preserved: %q", result.SessionID)
	}
}
