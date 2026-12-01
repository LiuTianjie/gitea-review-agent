package review

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/turning4th/codex-gitea/internal/model"
	"github.com/turning4th/codex-gitea/internal/ocr"
	"github.com/turning4th/codex-gitea/internal/store"
)

func TestIncrementalReviewsReuseDiscussionsAndKeepIndependentIssues(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "review.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gt := &fakeGitea{diff: diffWith("imports.go", 19, 45)}
	reviewer := &fakeCodex{}
	o := &Orchestrator{Store: st, Cache: &fakeCache{worktree: t.TempDir()}, Reviewers: []model.Reviewer{reviewer}, Gitea: gt}
	run := func(head string, result model.ReviewResult) {
		t.Helper()
		reviewer.result = &result
		if err := o.Process(ctx, prEvent("synchronized", head)); err != nil {
			t.Fatal(err)
		}
	}
	first := model.Finding{Path: "imports.go", Line: 19, Side: model.SideNew, Severity: model.SeverityMedium,
		Title: "回收快照会保留历史版本", Body: "回收只删除当前对象，历史版本仍然保存在桶中。"}
	run("first", model.ReviewResult{Findings: []model.Finding{first, first}})
	if len(gt.lastComments) != 1 {
		t.Fatalf("first discussion posted %d times", len(gt.lastComments))
	}
	pull, err := st.GetPull(ctx, prEvent("", "").PR)
	if err != nil {
		t.Fatal(err)
	}
	history, err := st.ListFindings(ctx, pull.ID)
	if err != nil || len(history) != 1 {
		t.Fatalf("initial history: %+v, %v", history, err)
	}
	key := history[0].Fingerprint
	reworded := first
	reworded.Line, reworded.Title, reworded.Severity = 45, "只删当前对象会留下旧的截图", model.SeverityHigh
	reworded.PriorFingerprint = key
	independent := model.Finding{Path: first.Path, Line: 45, Side: first.Side, Severity: model.SeverityLow,
		Title: "回收失败时重试计数未递增", Body: "失败事务回滚计数，会导致重试无法终止。", PriorFingerprint: "codex:unknown"}
	run("second", model.ReviewResult{Findings: []model.Finding{reworded, independent}, ResolvedFingerprints: []string{key}})
	if len(gt.lastComments) != 1 || !strings.Contains(gt.lastComments[0].Body, independent.Title) || strings.Contains(gt.lastBody, reworded.Title) || gt.lastEvent != model.ReviewEventRequestChanges {
		t.Fatalf("wrong update: %s %+v %s", gt.lastEvent, gt.lastComments, gt.lastBody)
	}
	history, err = st.ListFindings(ctx, pull.ID)
	if err != nil || len(history) != 2 || history[0].Fingerprint != key || history[0].Title != reworded.Title || history[0].Status != "open" || history[0].FirstSeenSHA != "first" || history[0].LastSeenSHA != "second" {
		t.Fatalf("lost original identity: %+v, %v", history, err)
	}
	reviewer.name = "claude"
	run("second", model.ReviewResult{Findings: []model.Finding{reworded}, ResolvedFingerprints: []string{key}})
	if len(gt.lastComments) != 0 || gt.lastEvent != model.ReviewEventRequestChanges {
		t.Fatalf("second reviewer repeated a discussion or lost its own verdict: %+v %s", gt.lastComments, gt.lastEvent)
	}
}

// Real adapter + SQLite + orchestrator; only OCR's executable and Gitea are
// substituted. Reproduce one PR's initial report, partial update and recovery.
func TestOCRPRUpdatesDoNotRepublishUnverifiedHistory(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "review.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	bin := filepath.Join(dir, "ocr")
	t.Setenv("OCR_QUALITY_REPORT", report)
	script := `#!/bin/sh
prev=""
for arg in "$@"; do
 if [ "$prev" = "--output" ]; then cat "$OCR_QUALITY_REPORT" > "$arg"; fi
 prev="$arg"
done
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runner := ocr.New(ocr.Options{Binary: bin, Model: "test", BaseURL: "https://example.invalid/v1", APIKey: "test", CodexHome: t.TempDir()})
	gt := &fakeGitea{diff: diffWith("calc.go", 19)}
	o := &Orchestrator{Store: st, Cache: &fakeCache{worktree: dir}, Reviewers: []model.Reviewer{runner}, Gitea: gt}
	run := func(head, raw string) {
		t.Helper()
		if err := os.WriteFile(report, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := o.Process(ctx, prEvent("synchronized", head)); err != nil {
			t.Fatal(err)
		}
	}
	run("first", ""+`{"status":"success","session_id":"first","comments":[{"path":"calc.go","start_line":19,"severity":"high","content":"Fixed later"},{"path":"other.go","start_line":9,"severity":"high","content":"Pending verification"}],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"calc.go"},{"path":"other.go"}],"completed":[{"path":"calc.go"},{"path":"other.go"}]}}}`)
	if gt.lastEvent != model.ReviewEventRequestChanges {
		t.Fatal("initial real high findings must block")
	}
	run("second", `{"status":"success","session_id":"second","comments":[],"manifest":{"terminal_state":"partial","coverage":{"selected":[{"path":"calc.go"},{"path":"other.go"}],"completed":[{"path":"calc.go"}],"failed":[{"path":"other.go","classification":"budget"}]}}}`)
	if gt.lastEvent != model.ReviewEventComment || len(gt.lastComments) != 0 {
		t.Fatalf("stale history blocked update: %s %+v", gt.lastEvent, gt.lastComments)
	}
	for _, old := range []string{"Fixed later", "Pending verification"} {
		if strings.Contains(gt.lastBody, old) {
			t.Fatalf("old body republished: %s", gt.lastBody)
		}
	}
	if !strings.Contains(gt.lastBody, "本轮关闭 1 条；另有 1 条历史记录待复核") || !strings.Contains(gt.lastBody, "仅完成部分文件审查") {
		t.Fatalf("missing honest status: %s", gt.lastBody)
	}
	pull, err := st.GetPull(ctx, model.PRRef{Owner: "alice", Repo: "repo", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(want map[string]string) {
		t.Helper()
		rows, err := st.ListFindings(ctx, pull.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range rows {
			if f.Status != want[f.Path] {
				t.Fatalf("%s status=%s, want %s", f.Path, f.Status, want[f.Path])
			}
		}
		if len(rows) != len(want) {
			t.Fatalf("lost retained history: %+v", rows)
		}
	}
	verify(map[string]string{"calc.go": "fixed", "other.go": "open"})
	run("third", `{"status":"success","session_id":"third","comments":[],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"other.go"}],"completed":[{"path":"other.go"}]}}}`)
	verify(map[string]string{"calc.go": "fixed", "other.go": "fixed"})
	if gt.lastEvent != model.ReviewEventComment || len(gt.lastComments) != 0 {
		t.Fatal("fixed findings reappeared")
	}
	// A genuine regression on a later commit must still reopen and block.
	run("fourth", `{"status":"success","session_id":"fourth","comments":[{"path":"calc.go","start_line":19,"severity":"high","content":"Fixed later"}],"manifest":{"terminal_state":"complete","coverage":{"selected":[{"path":"calc.go"}],"completed":[{"path":"calc.go"}]}}}`)
	verify(map[string]string{"calc.go": "open", "other.go": "fixed"})
	if gt.lastEvent != model.ReviewEventRequestChanges || len(gt.lastComments) != 1 {
		t.Fatal("genuine regression was suppressed")
	}
}

func TestFreshResultKeepsUnverifiedHistoryOutEvenWithoutManifest(t *testing.T) {
	prior := model.StoredFinding{Finding: model.Finding{Path: "a.go", Title: "old", Severity: model.SeverityCritical}, Fingerprint: "codex:old"}
	r := &model.ReviewResult{CurrentFindingsOnly: true, Summary: "背景节选或缺少覆盖清单"}
	reconcilePublishedFindings(r, []model.StoredFinding{prior}, "codex")
	if len(r.Findings) != 0 || len(r.ResolvedFingerprints) != 0 || !strings.Contains(r.Summary, "1 条历史记录待复核") {
		t.Fatalf("unexpected result: %+v", r)
	}
	// A model must not be able to disable legacy carry-forward using JSON.
	var untrusted model.ReviewResult
	if err := json.Unmarshal([]byte(`{"CurrentFindingsOnly":true,"current_findings_only":true}`), &untrusted); err != nil {
		t.Fatal(err)
	}
	if untrusted.CurrentFindingsOnly {
		t.Fatal("adapter metadata was accepted from JSON")
	}
}

func TestPriorPromptDoesNotInstructCopyingUnverifiedFindings(t *testing.T) {
	note := appendPriorFindingsNote("", []model.StoredFinding{{Finding: model.Finding{Path: "a.go", Title: "old"}, Fingerprint: "old"}})
	if strings.Contains(note, "无法从当前代码明确确认已经修复，请把它继续放入") || !strings.Contains(note, "无法核实的问题不得照抄") {
		t.Fatal("unsafe historical instruction")
	}
}
