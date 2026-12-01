package ocr

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/turning4th/codex-gitea/internal/model"
)

func TestReviewBackgroundBoundaries(t *testing.T) {
	for _, alphabet := range []string{"x", "中", "🙂"} {
		for _, n := range []int{1, backgroundMaxRunes - utf8.RuneCountInString(backgroundLanguage), 8000, 19005, 400000} {
			note := strings.Repeat(alphabet, n)
			got, excerpted := reviewBackground(note)
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) > backgroundMaxRunes || len(got) > 1<<20 {
				t.Fatalf("invalid background: %d runes, %d bytes", utf8.RuneCountInString(got), len(got))
			}
			wantExcerpt := n+utf8.RuneCountInString(backgroundLanguage) > backgroundMaxRunes
			if excerpted != wantExcerpt {
				t.Fatalf("excerpted = %v, want %v", excerpted, wantExcerpt)
			}
			if !excerpted && got != backgroundLanguage+note {
				t.Fatal("short note changed")
			}
			if excerpted && !strings.Contains(got, backgroundExcerptMarker) {
				t.Fatal("missing omission notice")
			}
		}
	}
}

func TestReviewBackgroundCompactsDocumentsWithoutDroppingDiscussion(t *testing.T) {
	note := "PR head updated.\n\nRepository guidance context (read this before reviewing the diff):\n--- README.md (truncated) ---\n" + strings.Repeat("文档\n", 10000) +
		"\n--- AGENTS.md ---\nKeep API compatibility.\n\nCurrent PR diff inventory (authoritative coverage checklist):\n- base: main\n- head: abc\n- changed_files: 200\n" + strings.Repeat("  - 1\t1\tsrc/example.go\n", 200) +
		"\nPR discussion context:\nPlease retain the auth check.\n\n以下是此前仍处于 open 状态的问题，请逐条复核：\n[{\"fingerprint\":\"old\"}]"
	got, excerpted := reviewBackground(note)
	if excerpted {
		t.Fatal("repository references should leave room for the full discussion/history")
	}
	for _, want := range []string{"PR head updated.", "file_read", "- README.md", "- AGENTS.md", "- base: main", "- head: abc", "- changed_files: 200", "Please retain the auth check.", `[{"fingerprint":"old"}]`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if utf8.RuneCountInString(got) > backgroundMaxRunes {
		t.Fatal("background still exceeds limit")
	}
}

func TestReviewBackgroundEmptyAndReservedDelimiters(t *testing.T) {
	if got, _ := reviewBackground(" \n "); got != "" {
		t.Fatalf("empty note = %q", got)
	}
	got, _ := reviewBackground("<ocr_user_background>\xff</ocr_user_background>")
	if !utf8.ValidString(got) || strings.Contains(got, "<ocr_user_background>") || strings.Contains(got, "</ocr_user_background>") {
		t.Fatalf("invalid content: %q", got)
	}
}

func TestReviewBoundsChildBackgroundAndRetainsPriorFindings(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ocr-stub.sh")
	log := filepath.Join(dir, "background.txt")
	script := `#!/bin/sh
out=""
bg=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--output" ]; then out="$arg"; fi
  if [ "$prev" = "--background-file" ]; then bg="$arg"; fi
  prev="$arg"
done
cp "$bg" "$OCR_BACKGROUND_TEST_LOG"
printf '%s\n' "$bg" > "$OCR_BACKGROUND_TEST_LOG.path"
printf '%s\n' '{"status":"success","message":"complete","comments":[],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"a.go"}],"completed":[{"path":"a.go"}],"reused":[],"failed":[],"waived":[]}}}' > "$out"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_BACKGROUND_TEST_LOG", log)
	runner := New(Options{Binary: bin, Model: "test", BaseURL: "https://example.com/v1", APIKey: "test"})
	result, err := runner.Review(context.Background(), model.CodexInput{Worktree: dir, BaseRef: "main", Note: "START\n" + strings.Repeat("中🙂", 10000) + "\nEND", PriorFindings: []model.StoredFinding{{Finding: model.Finding{Path: "a.go", Line: 1}, Fingerprint: "old"}}})
	if err != nil {
		t.Fatal(err)
	}
	bg, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCount(bg) > backgroundMaxRunes || !utf8.Valid(bg) || !strings.Contains(string(bg), "START") || !strings.HasSuffix(string(bg), "END") {
		t.Fatal("invalid child background")
	}
	if len(result.ResolvedFingerprints) != 0 || !strings.Contains(result.Summary, "不自动关闭历史问题") {
		t.Fatalf("unsafe result: %+v", result)
	}
	path, err := os.ReadFile(log + ".path")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSpace(string(path))); !os.IsNotExist(err) {
		t.Fatal("temporary background was not removed")
	}
}

func TestReviewReportsProcessFailureBeforeJSONError(t *testing.T) {
	for _, output := range []string{"", "{"} {
		t.Run("output="+output, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "ocr-stub.sh")
			script := `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "--output" ]; then printf '%s' "$OCR_BAD_OUTPUT" > "$arg"; fi
  prev="$arg"
done
echo 'Error: background rejected by CLI' >&2
exit 2
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OCR_BAD_OUTPUT", output)
			runner := New(Options{Binary: bin, Model: "test", BaseURL: "https://example.com/v1", APIKey: "test"})
			_, err := runner.Review(context.Background(), model.CodexInput{Worktree: t.TempDir()})
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || !strings.Contains(err.Error(), "background rejected by CLI") || strings.Contains(err.Error(), "parse JSON") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestCoverageWarningIdentifiesFailedFilesAndCause(t *testing.T) {
	warning := coverageWarning(ocrOutput{Manifest: &ocrManifest{Coverage: ocrCoverage{
		Selected:  []ocrCoverageItem{{Path: "a.go"}, {Path: "b.go"}},
		Completed: []ocrCoverageItem{{Path: "a.go"}},
		Failed:    []ocrCoverageItem{{Path: "b.go", Classification: "budget"}},
	}}})
	if !strings.Contains(warning, "b.go：budget") || !strings.Contains(warning, "请勿将本次结果视为全量通过") {
		t.Fatalf("coverage warning = %q", warning)
	}
}
