package review

import (
	"fmt"
	"strings"

	"github.com/turning4th/codex-gitea/internal/model"
)

func reconcilePublishedFindings(result *model.ReviewResult, prior []model.StoredFinding, agent string) {
	if !result.CurrentFindingsOnly {
		result.Findings = carryForwardFindings(result.Findings, prior, result.ResolvedFingerprints, agent)
		return
	}
	// Storage retains unverified records; only freshly confirmed findings belong
	// in this review's inline comments, count and blocking verdict.
	current := make(map[string]bool, len(result.Findings))
	for _, f := range result.Findings {
		current[effectiveFindingFingerprint(agent, f.Fingerprint())] = true
	}
	resolved := fingerprintSet(result.ResolvedFingerprints, agent)
	fixed, pending := 0, 0
	for _, f := range prior {
		fp := f.Fingerprint
		if fp == "" {
			fp = f.Finding.Fingerprint()
		}
		fp = effectiveFindingFingerprint(agent, fp)
		if current[fp] {
			continue
		}
		if resolved[fp] {
			fixed++
		} else {
			pending++
		}
	}
	if len(prior) > 0 {
		result.Summary = strings.TrimSpace(result.Summary + fmt.Sprintf("\n\n历史问题复核：本轮关闭 %d 条；另有 %d 条历史记录待复核。待复核记录保留在历史中，不重复发布为本轮缺陷，也不计入本轮阻断结论。", fixed, pending))
	}
}
