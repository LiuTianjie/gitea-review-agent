package ocr

import (
	"path/filepath"
	"strings"

	"github.com/turning4th/codex-gitea/internal/model"
)

// A path may occur in multiple coverage items. Require every selected item for
// that path to be reviewed, with no failed or waived item. Count equality for
// the whole manifest is not evidence that an unselected path was reviewed.
func reviewedPaths(m *ocrManifest) map[string]bool {
	result := make(map[string]bool)
	if m == nil {
		return result
	}
	selected, completed := map[string]int{}, map[string]int{}
	blocked := map[string]bool{}
	key := func(p string) string {
		if strings.TrimSpace(p) == "" {
			return ""
		}
		return filepath.Clean(p)
	}
	for _, item := range m.Coverage.Selected {
		selected[key(item.Path)]++
	}
	for _, item := range m.Coverage.Completed {
		completed[key(item.Path)]++
	}
	for _, item := range m.Coverage.Reused {
		completed[key(item.Path)]++
	}
	for _, item := range m.Coverage.Failed {
		blocked[key(item.Path)] = true
	}
	for _, item := range m.Coverage.Waived {
		blocked[key(item.Path)] = true
	}
	for path, n := range selected {
		if path != "" && n > 0 && completed[path] == n && !blocked[path] {
			result[path] = true
		}
	}
	return result
}

func resolvedPriorFindings(m *ocrManifest, prior []model.StoredFinding, current []model.Finding) []string {
	reviewed := reviewedPaths(m)
	var resolved []string
	for _, old := range prior {
		if !reviewed[filepath.Clean(old.Path)] || sameFindingPresent(old.Finding, current) {
			continue
		}
		fp := strings.TrimSpace(old.Fingerprint)
		if fp == "" {
			fp = old.Finding.Fingerprint()
		}
		resolved = append(resolved, fp)
	}
	return resolved
}

// Collapse literal repeat comments on the same location. Do not use fuzzy
// cross-file matching: similar symptoms can be independent defects.
func deduplicateComments(findings []model.Finding) []model.Finding {
	out := make([]model.Finding, 0, len(findings))
	for _, f := range findings {
		duplicate := -1
		body := strings.Join(strings.Fields(f.Body), " ")
		for i, previous := range out {
			if body != "" && filepath.Clean(previous.Path) == filepath.Clean(f.Path) && previous.Side == f.Side && abs(previous.Line-f.Line) <= 3 && strings.Join(strings.Fields(previous.Body), " ") == body {
				duplicate = i
				break
			}
		}
		if duplicate < 0 {
			out = append(out, f)
		} else if severityRank(f.Severity) > severityRank(out[duplicate].Severity) {
			out[duplicate] = f
		}
	}
	return out
}
