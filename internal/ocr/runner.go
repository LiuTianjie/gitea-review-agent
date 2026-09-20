// Package ocr adapts Alibaba OpenCodeReview to the reviewer's port used by the
// Gitea service. The service keeps ownership of webhooks, persistence, queueing
// and comment publishing; OpenCodeReview owns diff selection, grouping, bounded
// subtask execution and result positioning.
package ocr

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/turning4th/codex-gitea/internal/model"
	_ "modernc.org/sqlite"
)

const (
	defaultBinary          = "opencodereview"
	defaultMaxTokens       = 100000
	defaultMaxTokenBudget  = 4000000
	defaultConcurrency     = 4
	defaultTaskTimeoutMins = 15
)

// Options carries the existing service configuration into OpenCodeReview.
// API credentials are kept in the child process environment and never placed
// in argv, logs, or the OCR session manifest.
type Options struct {
	Binary             string
	Model              string
	BaseURL            string
	APIKey             string
	CodexHome          string
	CCSwitchConfigDir  string
	CCSwitchProviderID string
	Timeout            time.Duration
	Concurrency        int
	MaxTokens          int
	MaxTokensBudget    int
	FallbackTextRunner TextRunner
}

// TextRunner is the small part of the legacy Codex runner retained for
// answering /review comments. OpenCodeReview has no chat-resume command.
type TextRunner interface {
	GenerateText(ctx context.Context, worktree, prompt string) (string, error)
	Status(ctx context.Context) (string, error)
}

// Runner invokes the pinned OpenCodeReview binary and converts its JSON output
// to the service's stable ReviewResult contract.
type Runner struct {
	bin            string
	model          string
	baseURL        string
	apiKey         string
	codexHome      string
	ccSwitchDir    string
	ccProvider     string
	timeout        time.Duration
	concurrency    int
	maxTokens      int
	maxTokenBudget int
	fallback       TextRunner
}

var _ model.Reviewer = (*Runner)(nil)

func New(opts Options) *Runner {
	bin := strings.TrimSpace(opts.Binary)
	if env := strings.TrimSpace(os.Getenv("OCR_BIN")); env != "" {
		bin = env
	}
	if bin == "" {
		bin = defaultBinary
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	concurrency := opts.Concurrency
	if concurrency < 1 {
		concurrency = defaultConcurrency
	}
	if concurrency > 8 {
		concurrency = 8
	}
	maxTokens := opts.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	budget := opts.MaxTokensBudget
	if budget <= 0 {
		budget = defaultMaxTokenBudget
	}
	return &Runner{
		bin:            bin,
		model:          strings.TrimSpace(opts.Model),
		baseURL:        normalizeBaseURL(opts.BaseURL),
		apiKey:         strings.TrimSpace(opts.APIKey),
		codexHome:      strings.TrimSpace(opts.CodexHome),
		ccSwitchDir:    strings.TrimSpace(opts.CCSwitchConfigDir),
		ccProvider:     strings.TrimSpace(opts.CCSwitchProviderID),
		timeout:        timeout,
		concurrency:    concurrency,
		maxTokens:      maxTokens,
		maxTokenBudget: budget,
		fallback:       opts.FallbackTextRunner,
	}
}

func (r *Runner) Name() string { return "codex" }

// Review runs a fresh bounded OCR review. Worktrees are disposable, so prior
// session IDs are metadata only; the orchestrator supplies persisted findings.
func (r *Runner) Review(ctx context.Context, in model.CodexInput) (*model.ReviewResult, error) {
	if strings.TrimSpace(in.Worktree) == "" {
		return nil, errors.New("open-code-review: empty worktree")
	}
	endpoint, err := r.endpoint(ctx)
	if err != nil {
		return nil, err
	}

	outFile, err := os.CreateTemp("", "ocr-review-*.json")
	if err != nil {
		return nil, fmt.Errorf("open-code-review: create output: %w", err)
	}
	outPath := outFile.Name()
	_ = outFile.Close()
	defer os.Remove(outPath)

	backgroundPath := ""
	background, backgroundExcerpted := reviewBackground(in.Note)
	if background != "" {
		f, createErr := os.CreateTemp("", "ocr-background-*.md")
		if createErr != nil {
			return nil, fmt.Errorf("open-code-review: create background: %w", createErr)
		}
		backgroundPath = f.Name()
		defer os.Remove(backgroundPath)
		if _, writeErr := f.WriteString(background); writeErr != nil {
			_ = f.Close()
			return nil, fmt.Errorf("open-code-review: write background: %w", writeErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			return nil, fmt.Errorf("open-code-review: close background: %w", closeErr)
		}
	}

	args := []string{
		"review",
		"--repo", in.Worktree,
		"--from", firstNonEmpty(in.BaseRef, "main"),
		"--to", "HEAD",
		"--format", "json",
		"--audience", "agent",
		"--output", outPath,
		"--concurrency", fmt.Sprintf("%d", r.concurrency),
		"--timeout", fmt.Sprintf("%d", taskTimeoutMinutes(r.timeout)),
		"--max-tokens", fmt.Sprintf("%d", r.maxTokens),
		"--max-tokens-budget", fmt.Sprintf("%d", r.maxTokenBudget),
	}
	if backgroundPath != "" {
		args = append(args, "--background-file", backgroundPath)
	}

	stdout, stderr, runErr := r.run(ctx, in.Worktree, args, endpoint)
	data, readErr := os.ReadFile(outPath)
	if readErr != nil {
		if runErr != nil {
			return nil, fmt.Errorf("open-code-review failed: %w: %s", runErr, trimOutput(stderr, stdout))
		}
		return nil, fmt.Errorf("open-code-review: read result: %w", readErr)
	}
	var payload ocrOutput
	if err := json.Unmarshal(data, &payload); err != nil {
		if runErr != nil {
			return nil, fmt.Errorf("open-code-review failed: %w: %s", runErr, trimOutput(stderr, stdout))
		}
		return nil, fmt.Errorf("open-code-review: parse JSON: %w (stderr: %s)", err, trimOutput(stderr, stdout))
	}
	result := convertResult(payload, in.PriorFindings)
	// A valid JSON manifest is not evidence that the review succeeded. OCR
	// emits one even when every selected item failed (for example on budget).
	if payload.Manifest != nil && len(result.Findings) == 0 {
		c := payload.Manifest.Coverage
		if payload.Manifest.TerminalState == "failed" || (len(c.Failed) > 0 && len(c.Completed)+len(c.Reused) == 0) {
			return nil, fmt.Errorf("open-code-review: review failed with no completed coverage: %s\n%s", payload.Message, coverageWarning(payload))
		}
	}
	if backgroundExcerpted {
		result.ResolvedFingerprints = nil
		result.Summary = strings.TrimSpace(result.Summary + "\n\n背景上下文超过 8000 字符，已使用首尾节选；本次不自动关闭历史问题。")
	}
	if payload.SessionID != "" {
		result.SessionID = "ocr:" + payload.SessionID
	}
	if warning := coverageWarning(payload); warning != "" {
		result.Summary = strings.TrimSpace(result.Summary + "\n\n" + warning)
	}
	// OCR can publish a partial manifest with a zero exit status. The comments
	// remain useful, so retain them and expose the partial coverage in summary;
	// a completely failed run with no usable report is still an error.
	if runErr != nil && len(result.Findings) == 0 && payload.Manifest == nil {
		return nil, fmt.Errorf("open-code-review failed: %w: %s", runErr, trimOutput(stderr, stdout))
	}
	return result, nil
}

// Ask keeps the existing /review conversational path alive through the legacy
// text runner. It is deliberately one-shot: OCR sessions are review manifests,
// not Codex chat transcripts.
func (r *Runner) Ask(ctx context.Context, _ string, worktree, question string) (string, error) {
	if r.fallback == nil {
		return "", errors.New("open-code-review: conversational questions are unavailable")
	}
	return r.fallback.GenerateText(ctx, worktree, "请基于当前工作树回答下面的 review 问题，使用简体中文。\n\n"+strings.TrimSpace(question))
}

func (r *Runner) Status(ctx context.Context) (string, error) {
	if r.fallback != nil {
		return r.fallback.Status(ctx)
	}
	if _, err := exec.LookPath(r.bin); err != nil {
		return "OpenCodeReview 不可用: " + err.Error(), err
	}
	if _, err := r.endpoint(ctx); err != nil {
		return "OpenCodeReview 配置不可用: " + err.Error(), err
	}
	return "OpenCodeReview 已安装，配置完整", nil
}

type endpoint struct {
	baseURL string
	token   string
	model   string
}

func (r *Runner) endpoint(ctx context.Context) (endpoint, error) {
	ep := endpoint{baseURL: normalizeBaseURL(r.baseURL), token: r.apiKey, model: r.model}
	if ep.baseURL == "" || ep.model == "" || ep.token == "" {
		fromDB, err := readCCSwitchProvider(ctx, r.ccSwitchDir, r.ccProvider)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return endpoint{}, err
		}
		if ep.baseURL == "" {
			ep.baseURL = fromDB.baseURL
		}
		if ep.model == "" {
			ep.model = fromDB.model
		}
		if ep.token == "" {
			ep.token = fromDB.token
		}
	}
	if ep.token == "" {
		ep.token = authFileToken(r.codexHome)
	}
	if ep.baseURL == "" {
		return endpoint{}, errors.New("missing Codex/OpenCodeReview base URL")
	}
	if ep.model == "" {
		return endpoint{}, errors.New("missing review model")
	}
	if ep.token == "" {
		return endpoint{}, errors.New("missing review API token")
	}
	return ep, nil
}

func (r *Runner) run(ctx context.Context, dir string, args []string, ep endpoint) (stdout, stderr []byte, err error) {
	if _, err := exec.LookPath(r.bin); err != nil && !filepath.IsAbs(r.bin) {
		return nil, nil, fmt.Errorf("find %s: %w", r.bin, err)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, r.bin, args...)
	cmd.Dir = dir
	cmd.Env = ocrEnv(ep, r.codexHome)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	var out, stderrBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderrBuf
	err = cmd.Run()
	if cmdCtx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("timed out after %s", r.timeout)
	}
	return out.Bytes(), stderrBuf.Bytes(), err
}

func ocrEnv(ep endpoint, home string) []string {
	blocked := map[string]bool{
		"OCR_LLM_URL": true, "OCR_LLM_TOKEN": true, "OCR_LLM_MODEL": true,
		"OCR_LLM_PROTOCOL": true, "OCR_CONFIG_PATH": true, "OCR_NO_UPDATE": true,
		"GITEA_TOKEN": true, "CODEX_API_KEY": true, "ANTHROPIC_API_KEY": true,
	}
	env := make([]string, 0, len(os.Environ())+8)
	for _, item := range os.Environ() {
		key := item
		if i := strings.IndexByte(item, '='); i >= 0 {
			key = item[:i]
		}
		if !blocked[key] {
			env = append(env, item)
		}
	}
	if home == "" {
		home = os.TempDir()
	}
	ocrHome := filepath.Join(home, "opencodereview-home")
	_ = os.MkdirAll(ocrHome, 0o700)
	env = append(env,
		"HOME="+ocrHome,
		"OCR_LLM_URL="+ep.baseURL,
		"OCR_LLM_TOKEN="+ep.token,
		"OCR_LLM_MODEL="+ep.model,
		"OCR_LLM_PROTOCOL=openai-responses",
		"OCR_NO_UPDATE=1",
	)
	return env
}

type ocrOutput struct {
	Status    string       `json:"status"`
	Message   string       `json:"message"`
	Comments  []ocrComment `json:"comments"`
	SessionID string       `json:"session_id"`
	Summary   ocrSummary   `json:"summary"`
	Manifest  *ocrManifest `json:"manifest"`
}

type ocrComment struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Category  string `json:"category"`
	Severity  string `json:"severity"`
}

type ocrSummary struct {
	FilesReviewed  int64 `json:"files_reviewed"`
	Comments       int64 `json:"comments"`
	BudgetExceeded bool  `json:"budget_exceeded"`
}

type ocrManifest struct {
	TerminalState string      `json:"terminal_state"`
	Coverage      ocrCoverage `json:"coverage"`
}

type ocrCoverage struct {
	Selected  []ocrCoverageItem `json:"selected"`
	Completed []ocrCoverageItem `json:"completed"`
	Reused    []ocrCoverageItem `json:"reused"`
	Failed    []ocrCoverageItem `json:"failed"`
	Waived    []ocrCoverageItem `json:"waived"`
}

type ocrCoverageItem struct {
	Path           string `json:"path"`
	Classification string `json:"classification"`
}

func convertResult(payload ocrOutput, prior []model.StoredFinding) *model.ReviewResult {
	result := &model.ReviewResult{Summary: strings.TrimSpace(payload.Message), OverallSeverity: model.Severity("none"), CurrentFindingsOnly: true}
	if result.Summary == "" {
		result.Summary = "OpenCodeReview 完成审查。"
	}
	for _, c := range payload.Comments {
		body := strings.TrimSpace(c.Content)
		if body == "" || strings.TrimSpace(c.Path) == "" {
			continue
		}
		severity := normalizeSeverity(c.Severity)
		title := firstLine(body)
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120]) + "…"
		}
		tags := []string{"open-code-review"}
		if c.Category != "" {
			tags = append(tags, strings.ToLower(strings.TrimSpace(c.Category)))
		}
		result.Findings = append(result.Findings, model.Finding{
			Path: c.Path, Line: c.StartLine, Side: model.SideNew, Severity: severity,
			Title: title, Body: body, Tags: tags,
		})
		if severityRank(severity) > severityRank(result.OverallSeverity) {
			result.OverallSeverity = severity
		}
	}
	result.Findings = deduplicateComments(result.Findings)
	// A failure elsewhere must not keep repaired findings on a fully reviewed
	// file open. Unselected, failed and waived paths remain unverified.
	result.ResolvedFingerprints = resolvedPriorFindings(payload.Manifest, prior, result.Findings)

	sortFindings(result.Findings)
	return result
}

func coverageComplete(m *ocrManifest) bool {
	if m == nil {
		return false
	}
	return len(m.Coverage.Failed) == 0 && len(m.Coverage.Selected) ==
		len(m.Coverage.Completed)+len(m.Coverage.Reused)+len(m.Coverage.Waived)
}

func coverageWarning(p ocrOutput) string {
	if p.Manifest == nil {
		if p.Status == "success" {
			return "OpenCodeReview 未返回覆盖清单，结果仅按已返回 comments 处理。"
		}
		return "OpenCodeReview 未生成完整覆盖清单。"
	}
	if coverageComplete(p.Manifest) {
		return ""
	}
	warning := fmt.Sprintf("OpenCodeReview 仅完成部分文件审查：已选 %d，完成 %d，失败 %d，跳过 %d；请勿将本次结果视为全量通过。",
		len(p.Manifest.Coverage.Selected), len(p.Manifest.Coverage.Completed)+len(p.Manifest.Coverage.Reused),
		len(p.Manifest.Coverage.Failed), len(p.Manifest.Coverage.Waived))
	for _, item := range p.Manifest.Coverage.Failed {
		warning += fmt.Sprintf("\n- %s：%s", item.Path, firstNonEmpty(item.Classification, "unknown"))
	}
	return warning
}

func sameFindingPresent(old model.Finding, current []model.Finding) bool {
	for _, now := range current {
		if filepath.Clean(now.Path) == filepath.Clean(old.Path) && strings.TrimSpace(now.Title) == strings.TrimSpace(old.Title) {
			return true
		}
	}
	return false
}

func readCCSwitchProvider(ctx context.Context, dir, providerID string) (endpoint, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "/cc-switch"
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "cc-switch.db"))
	if err != nil {
		return endpoint{}, err
	}
	defer db.Close()
	query := `SELECT settings_config FROM providers WHERE app_type='codex' AND id=?`
	args := []any{providerID}
	if strings.TrimSpace(providerID) == "" {
		query = `SELECT settings_config FROM providers WHERE app_type='codex' ORDER BY is_current DESC LIMIT 1`
		args = nil
	}
	var raw string
	if err := db.QueryRowContext(ctx, query, args...).Scan(&raw); err != nil {
		return endpoint{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return endpoint{}, err
	}
	var ep endpoint
	for _, key := range []string{"base_url", "baseUrl", "baseURL"} {
		var value string
		if v := fields[key]; len(v) > 0 && json.Unmarshal(v, &value) == nil && strings.TrimSpace(value) != "" {
			ep.baseURL = normalizeBaseURL(value)
			break
		}
	}
	for _, key := range []string{"api_key", "apiKey", "token"} {
		var value string
		if v := fields[key]; len(v) > 0 && json.Unmarshal(v, &value) == nil && strings.TrimSpace(value) != "" {
			ep.token = strings.TrimSpace(value)
			break
		}
	}
	// cc-switch's Codex provider schema keeps credentials in the same shapes
	// used by its generated Codex config: auth.OPENAI_API_KEY (current),
	// env.OPENAI_API_KEY (legacy), or an experimental bearer token embedded in
	// the provider's TOML. Keep all of these compatible without logging them.
	for _, container := range []string{"auth", "env"} {
		var nested map[string]json.RawMessage
		if v := fields[container]; len(v) == 0 || json.Unmarshal(v, &nested) != nil {
			continue
		}
		var value string
		if v := nested["OPENAI_API_KEY"]; len(v) > 0 && json.Unmarshal(v, &value) == nil && strings.TrimSpace(value) != "" {
			ep.token = strings.TrimSpace(value)
			break
		}
	}
	var configText string
	if v := fields["config"]; len(v) > 0 {
		_ = json.Unmarshal(v, &configText)
	}
	for _, line := range strings.Split(configText, "\n") {
		line = strings.TrimSpace(line)
		for key, target := range map[string]*string{"base_url = ": &ep.baseURL, "model = ": &ep.model} {
			if value, ok := strings.CutPrefix(line, key); ok {
				*target = strings.Trim(strings.TrimSpace(value), `"`)
				if target == &ep.baseURL {
					*target = normalizeBaseURL(*target)
				}
			}
		}
	}
	if ep.token == "" {
		ep.token = experimentalBearerToken(configText)
	}
	return ep, nil
}

func experimentalBearerToken(configText string) string {
	for _, rawLine := range strings.Split(configText, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		value, ok := strings.CutPrefix(line, "experimental_bearer_token =")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"`)
		if value != "" {
			return value
		}
	}
	return ""
}

func authFileToken(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		return ""
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return ""
	}
	if tokens, ok := raw["tokens"].(map[string]any); ok {
		if v, ok := tokens["access_token"].(string); ok {
			return strings.TrimSpace(v)
		}
	}
	if v, ok := raw["access_token"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func normalizeBaseURL(v string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return ""
	}
	return v
}

func normalizeSeverity(v string) model.Severity {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "critical":
		return model.SeverityCritical
	case "high":
		return model.SeverityHigh
	case "medium":
		return model.SeverityMedium
	case "low":
		return model.SeverityLow
	default:
		return model.SeverityMedium
	}
}

func severityRank(s model.Severity) int {
	switch s {
	case model.SeverityCritical:
		return 4
	case model.SeverityHigh:
		return 3
	case model.SeverityMedium:
		return 2
	case model.SeverityLow:
		return 1
	case model.SeverityInfo:
		return 0
	default:
		return -1
	}
}

func firstLine(s string) string {
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#- *"))
		if line != "" {
			return line
		}
	}
	return "OpenCodeReview finding"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
func taskTimeoutMinutes(d time.Duration) int {
	n := int(d / time.Minute)
	if n < 1 {
		return 1
	}
	if n > 60 {
		return 60
	}
	return n
}
func trimOutput(stderr, stdout []byte) string {
	s := strings.TrimSpace(string(stderr))
	if s == "" {
		s = strings.TrimSpace(string(stdout))
	}
	if len(s) > 2000 {
		s = s[len(s)-2000:]
	}
	return s
}

// Keep deterministic output ordering in tests and in summary persistence.
func sortFindings(fs []model.Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Path != fs[j].Path {
			return fs[i].Path < fs[j].Path
		}
		return fs[i].Line < fs[j].Line
	})
}
