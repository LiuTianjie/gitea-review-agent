package ocr

import (
	"strings"
	"unicode/utf8"
)

// OpenCodeReview v1.12.6 limits sanitized background files to 8000 runes.
// Count the language instruction too, and never split a UTF-8 character.
const backgroundMaxRunes = 8000
const backgroundLanguage = "请使用简体中文输出所有 review comment、标题和说明。\n" +
	"审查准则：只报告当前变更引入且可由源码和调用链证实的实际缺陷；核对现有修复、清理路径、业务协议和相关测试。历史评论仅为待核实线索，无法核实不等于仍然存在，不要照抄。不要将风格偏好、假设性风险或未检查的下游行为判为故障。同一根因只报告一次，严重性须匹配实际触发条件和影响范围。\n\n"
const backgroundExcerptMarker = "\n\n[背景过长，以下内容为首尾节选，中间部分已省略。请读取当前版本的仓库规则和相关源码；不要把未核实的历史问题视为已修复。]\n\n"

// reviewBackground first replaces duplicated repository documents and diff
// inventories with references that OCR can read at the reviewed Git ref. Only
// if the remaining discussion/history still exceeds the limit do we excerpt it.
// The boolean reports actual omissions, so callers can retain prior findings.
func reviewBackground(note string) (string, bool) {
	note = strings.TrimSpace(strings.ToValidUTF8(note, "�"))
	if note == "" {
		return "", false
	}
	// These delimiters are reserved by OCR's background-file loader.
	note = strings.NewReplacer("<ocr_user_background>", "&lt;ocr_user_background&gt;", "</ocr_user_background>", "&lt;/ocr_user_background&gt;").Replace(note)
	if utf8.RuneCountInString(backgroundLanguage+note) <= backgroundMaxRunes {
		return backgroundLanguage + note, false
	}
	note = compactRepositoryBackground(note)
	content := backgroundLanguage + note
	if utf8.RuneCountInString(content) <= backgroundMaxRunes {
		return content, false
	}
	available := backgroundMaxRunes - utf8.RuneCountInString(backgroundLanguage+backgroundExcerptMarker)
	runes := []rune(note)
	head := available / 2
	tail := available - head
	return backgroundLanguage + string(runes[:head]) + backgroundExcerptMarker + string(runes[len(runes)-tail:]), true
}

func compactRepositoryBackground(note string) string {
	const guidance = "Repository guidance context (read this before reviewing the diff):\n"
	const inventory = "Current PR diff inventory (authoritative coverage checklist):\n"
	const discussion = "PR discussion context:\n"
	const prior = "以下是此前仍处于 open 状态的问题，请逐条复核：\n"
	for _, heading := range []string{guidance, inventory} {
		start := strings.Index(note, heading)
		if start < 0 {
			continue
		}
		end := len(note)
		for _, next := range []string{inventory, discussion, prior} {
			if i := strings.Index(note[start+len(heading):], next); i >= 0 && start+len(heading)+i < end {
				end = start + len(heading) + i
			}
		}
		section := note[start:end]
		var replacement strings.Builder
		if heading == guidance {
			replacement.WriteString(heading + "Read the following repository files with file_read at the reviewed ref before reviewing. Apply path-specific instructions only to matching paths; use README for project contracts. Full document bodies are available in Git.\n")
			for _, line := range strings.Split(section, "\n") {
				if strings.HasPrefix(line, "--- ") && strings.HasSuffix(line, " ---") {
					path := strings.TrimSuffix(strings.TrimPrefix(line, "--- "), " ---")
					path = strings.TrimSuffix(path, " (truncated)")
					replacement.WriteString("- " + path + "\n")
				}
			}
			// Only replace a known document section with usable file references.
			if !strings.Contains(replacement.String(), "\n- ") {
				continue
			}
		} else {
			replacement.WriteString(heading + "Use OCR's selected-file manifest and the complete Git diff as the coverage checklist; inspect all relevant changed files and risky call paths.\n")
			for _, line := range strings.Split(section, "\n") {
				for _, prefix := range []string{"- base: ", "- head: ", "- changed_files: "} {
					if strings.HasPrefix(line, prefix) {
						replacement.WriteString(line + "\n")
					}
				}
			}
		}
		note = note[:start] + replacement.String() + "\n" + note[end:]
	}
	return note
}
