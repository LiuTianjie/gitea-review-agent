package review

import (
	"path"
	"strings"
	"unicode"

	"github.com/turning4th/codex-gitea/internal/model"
)

func storedFingerprint(f model.StoredFinding) string {
	fp := f.Fingerprint
	if fp == "" {
		fp = f.Finding.Fingerprint()
	}
	return effectiveFindingFingerprint(f.Agent, fp)
}

func matchOpenFinding(f model.Finding, open []model.StoredFinding, agent string) *model.StoredFinding {
	ref := strings.TrimSpace(f.PriorFingerprint)
	if ref != "" && !strings.Contains(ref, ":") {
		ref = effectiveFindingFingerprint(agent, ref)
	}
	var match *model.StoredFinding
	bestRank := 0
	for i := range open {
		old := &open[i]
		if path.Clean(f.Path) != path.Clean(old.Path) || f.Side != old.Side {
			continue
		}
		if ref != "" && storedFingerprint(*old) == ref {
			return old
		}
		if !sameFindingAtAnchor(f, old.Finding) {
			continue
		}
		rank := 1
		if normalizeAgentName(old.Agent) == agent {
			rank++
		}
		if f.Title == old.Title && f.Body == old.Body {
			rank += 2
		}
		if rank > bestRank {
			match = old
			bestRank = rank
		}
	}
	return match
}

// Older reviews have no explicit links between findings. Require the same
// diff side and nearby lines, then compare the failure and its evidence.
// Location alone would swallow separate defects in the same statement.
func sameFindingAtAnchor(a, b model.Finding) bool {
	if path.Clean(a.Path) != path.Clean(b.Path) || a.Side != b.Side || a.Line < 1 || b.Line < 1 || a.Line-b.Line > 3 || b.Line-a.Line > 3 {
		return false
	}
	bodyA, bodyB := strings.TrimSpace(a.Body), strings.TrimSpace(b.Body)
	titleA, titleB := strings.TrimSpace(a.Title), strings.TrimSpace(b.Title)
	if bodyA == bodyB {
		return (titleA != "" && titleA == titleB && (bodyA != "" || a.Line == b.Line)) || (bodyA != "" && textOverlap(titleA, titleB) >= 0.75)
	}
	titleScore := textOverlap(titleA, titleB)
	if titleScore < 0.75 {
		return false
	}
	bodyScore := textOverlap(bodyA, bodyB)
	return bodyScore >= 0.80 || (bodyScore >= 0.50 && (titleA == titleB || shareCodeReferences(bodyA, bodyB)))
}

// Adjacent character pairs also work for reviewer output without word
// boundaries (in particular Simplified Chinese).
func textOverlap(a, b string) float64 {
	pairs := func(s string) map[[2]rune]bool {
		out := make(map[[2]rune]bool)
		var last rune
		for _, r := range strings.ToLower(s) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				if last != 0 {
					out[[2]rune{last, r}] = true
				}
				last = r
			}
		}
		return out
	}
	x, y := pairs(a), pairs(b)
	if min(len(x), len(y)) < 4 {
		return 0
	}
	common := 0
	for pair := range x {
		if y[pair] {
			common++
		}
	}
	return 2 * float64(common) / float64(len(x)+len(y))
}

func shareCodeReferences(a, b string) bool {
	quoted := func(s string) map[string]bool {
		parts := strings.Split(s, "`")
		refs := make(map[string]bool)
		for i := 1; i+1 < len(parts); i += 2 {
			if ref := strings.TrimSpace(parts[i]); len(ref) >= 3 {
				refs[ref] = true
			}
		}
		return refs
	}
	left, right := quoted(a), quoted(b)
	common := 0
	for ref := range left {
		if right[ref] {
			common++
		}
	}
	return common >= 2
}
