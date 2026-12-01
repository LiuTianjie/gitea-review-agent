package review

import (
	"fmt"
	"slices"
	"strings"

	"github.com/turning4th/codex-gitea/internal/model"
)

// Keep reviewer state and the verdict independent from the decision to open a
// new discussion. A successfully stored open finding has already appeared in
// a Gitea review, including findings originally published only in the summary.
func reconcilePublishedFindings(result *model.ReviewResult, open []model.StoredFinding, agent string) []model.Finding {
	agent = normalizeAgentName(agent)
	var current []model.Finding
	for _, f := range result.Findings {
		if old := matchOpenFinding(f, open, agent); old != nil {
			f.MatchedFingerprint = strings.TrimPrefix(storedFingerprint(*old), normalizeAgentName(old.Agent)+":")
		}
		i := slices.IndexFunc(current, func(other model.Finding) bool {
			return f.Fingerprint() == other.Fingerprint() || sameFindingAtAnchor(f, other)
		})
		if i < 0 {
			current = append(current, f)
			continue
		}
		identity := firstNonEmpty(current[i].MatchedFingerprint, f.MatchedFingerprint)
		if severityRank(f.Severity) > severityRank(current[i].Severity) {
			current[i] = f
		}
		current[i].MatchedFingerprint = identity
	}
	result.Findings = current
	result.OverallSeverity = highestSeverity(current, result.OverallSeverity)

	confirmed := make(map[string]bool, len(current))
	var newFindings []model.Finding
	for _, f := range current {
		confirmed[effectiveFindingFingerprint(agent, f.Fingerprint())] = true
		if f.MatchedFingerprint == "" {
			newFindings = append(newFindings, f)
		}
	}

	resolved := fingerprintSet(result.ResolvedFingerprints, agent)
	result.ResolvedFingerprints = nil
	fixed, pending := 0, 0
	for _, old := range open {
		fp := storedFingerprint(old)
		if normalizeAgentName(old.Agent) != agent || confirmed[fp] {
			continue
		}
		if resolved[fp] {
			result.ResolvedFingerprints = append(result.ResolvedFingerprints, strings.TrimPrefix(fp, agent+":"))
			fixed++
			continue
		}
		pending++
		if !result.CurrentFindingsOnly && severityRank(old.Severity) > severityRank(result.OverallSeverity) {
			result.OverallSeverity = old.Severity
		}
	}
	if result.CurrentFindingsOnly && (fixed+pending > 0 || len(current) > len(newFindings)) {
		result.Summary = strings.TrimSpace(result.Summary + fmt.Sprintf("\n\n历史问题复核：本轮关闭 %d 条；另有 %d 条历史记录待复核。待复核记录保留在历史中，不重复发布为本轮缺陷，也不计入本轮阻断结论。", fixed, pending))
	}
	return newFindings
}
