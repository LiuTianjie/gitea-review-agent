package ocr

import (
	"strings"
	"testing"

	"github.com/turning4th/codex-gitea/internal/model"
)

func TestPartialReviewClosesOnlyFullyReviewedPriorPaths(t *testing.T) {
	m := &ocrManifest{TerminalState: "partial", Coverage: ocrCoverage{
		Selected:  []ocrCoverageItem{{Path: "fixed.go"}, {Path: "failed.go"}, {Path: "waived.go"}, {Path: "split.go"}, {Path: "split.go"}, {Path: "reused.go"}},
		Completed: []ocrCoverageItem{{Path: "fixed.go"}, {Path: "split.go"}},
		Reused:    []ocrCoverageItem{{Path: "reused.go"}},
		Failed:    []ocrCoverageItem{{Path: "failed.go"}, {Path: "split.go"}},
		Waived:    []ocrCoverageItem{{Path: "waived.go"}},
	}}
	var prior []model.StoredFinding
	for _, path := range []string{"fixed.go", "failed.go", "waived.go", "split.go", "reused.go", "not-selected.go"} {
		prior = append(prior, model.StoredFinding{Finding: model.Finding{Path: path, Line: 10, Title: "old defect"}, Fingerprint: path})
	}
	r := convertResult(ocrOutput{Manifest: m}, prior)
	if !r.CurrentFindingsOnly {
		t.Fatal("adapter did not identify a fresh current-input report")
	}
	if got := strings.Join(r.ResolvedFingerprints, ","); got != "fixed.go,reused.go" {
		t.Fatalf("resolved = %q", got)
	}
	if len(r.Findings) != 0 {
		t.Fatalf("historical findings leaked: %+v", r.Findings)
	}
}

func TestCompleteCoverageDoesNotResolveUnselectedOrWaivedHistory(t *testing.T) {
	prior := []model.StoredFinding{{Finding: model.Finding{Path: "other.go"}, Fingerprint: "other"}, {Finding: model.Finding{Path: "skip.go"}, Fingerprint: "skip"}}
	r := convertResult(ocrOutput{Manifest: &ocrManifest{TerminalState: "complete", Coverage: ocrCoverage{Selected: []ocrCoverageItem{{Path: "current.go"}, {Path: "skip.go"}}, Completed: []ocrCoverageItem{{Path: "current.go"}}, Waived: []ocrCoverageItem{{Path: "skip.go"}}}}}, prior)
	if len(r.ResolvedFingerprints) != 0 {
		t.Fatalf("unsafe closure: %v", r.ResolvedFingerprints)
	}
}

func TestHistoryMatchingUsesIssueIdentityInsteadOfNearbyLine(t *testing.T) {
	old := model.Finding{Path: "a.go", Line: 10, Title: "old defect"}
	if sameFindingPresent(old, []model.Finding{{Path: "a.go", Line: 10, Title: "unrelated defect"}}) {
		t.Fatal("a different problem on the same line kept repaired history alive")
	}
	if !sameFindingPresent(old, []model.Finding{{Path: "a.go", Line: 100, Title: "old defect"}}) {
		t.Fatal("moving lines alone resolved an existing issue")
	}
}

func TestDuplicateCommentsDoNotMultiplySameLocation(t *testing.T) {
	f := model.Finding{Path: "a.go", Line: 10, Side: model.SideNew, Body: "same defect", Severity: model.SeverityMedium}
	same := f
	same.Line = 11
	same.Body = "same\n defect"
	same.Severity = model.SeverityHigh
	other := f
	other.Path = "b.go"
	distant := f
	distant.Line = 100
	got := deduplicateComments([]model.Finding{f, same, other, distant})
	if len(got) != 3 || got[0].Severity != model.SeverityHigh {
		t.Fatalf("dedup = %+v", got)
	}
}
