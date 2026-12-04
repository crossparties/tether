package safety

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/crossparties/tether/internal/mount"
)

const maxContentScanBytes = 256 * 1024

var (
	// Gate 1: shell/batch/interpreter script extensions that escalate on write.
	// Note: .ts and .js are intentionally excluded from unconditional extension escalation
	// so normal TypeScript/JavaScript source code edits (e.g. src/api.ts) remain routine,
	// while still escalating if they carry a shebang (#!) or fail Gate 2 content checks.
	executableWriteExtensions = map[string]bool{
		".sh":   true,
		".bash": true,
		".zsh":  true,
		".fish": true,
		".ps1":  true,
		".bat":  true,
		".cmd":  true,
		".py":   true,
		".rb":   true,
		".pl":   true,
		".mjs":  true,
		".cjs":  true,
	}

	// Gate 2: pre-compiled package-level credential & exfiltration heuristics.
	reAWSAccessKey  = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)
	reGitHubToken   = regexp.MustCompile(`(?:ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{22,})`)
	reOpenAISecret  = regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`)
	reSlackToken    = regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`)
	rePEMPrivateKey = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
	reGenericSecret = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|access[_-]?key)\s*[:=]\s*["'][^"'\r\n]{8,}["']`)
	reCredentialURL = regexp.MustCompile(`(?i)https?://([^\s/"'<>?]+)(?:/[^\s?"'<>]*)?\?(?:[^\s"'<>]*&)?(password|passwd|secret|token|api[_-]?key|access[_-]?key)=[^&\s"'<>]+`)
)

// RiskLevel classifies whether an agent tool invocation can auto-run or requires explicit human approval.
type RiskLevel string

const (
	RiskLow  RiskLevel = "LOW"
	RiskHigh RiskLevel = "HIGH"
)

// ApprovalChoice represents the user's interactive decision on a high-risk proposal.
type ApprovalChoice int

const (
	ChoiceApproveAndRun  ApprovalChoice = iota // [Setujui & Jalankan]
	ChoiceViewFullDiff                         // [Lihat Diff Lengkap]
	ChoiceRejectAction                         // [Tolak Aksi Ini]
	ChoiceCancelAllTasks                       // [Batalkan Seluruh Task]
)

// ApprovalMenuLabels returns the 4 canonical Indonesian interactive menu labels for the approval gate.
func ApprovalMenuLabels() []string {
	return []string{
		"[Setujui & Jalankan]",
		"[Lihat Diff Lengkap]",
		"[Tolak Aksi Ini]",
		"[Batalkan Seluruh Task]",
	}
}

// Proposal encapsulates a tool or file-mutation action evaluated by the safety policy gate.
type Proposal struct {
	AgentName        string
	ToolName         string
	Target           string
	Risk             RiskLevel
	Reason           string
	DiffPreview      string
	FullDiff         string
	RequiresApproval bool
}

// ClassifyRisk deterministically classifies a tool invocation and target into RiskLow or RiskHigh
// per PRD §3.6:
//   - Low Risk (Auto-Approve): reading files, inspecting directory structures, grep logs,
//     writing to temporary cache files (.tmp) inside workspace.
//   - High Risk (Mandatory Escalation): modifying source code files, deleting files,
//     changing dependency files (go.mod, package.json), and shell command executions.
func ClassifyRisk(toolName, target string) (RiskLevel, string) {
	normTool := strings.ToLower(strings.TrimSpace(toolName))
	normTarget := strings.TrimSpace(target)

	// Always protect sensitive credential/substrate files regardless of tool.
	if isSensitiveTarget(normTarget) {
		return RiskHigh, "Menyentuh file sensitif atau database internal (" + normTarget + ")"
	}

	switch normTool {
	case "read", "/read", "read_file", "view_file", "list", "list_dir", "list_files",
		"glob", "grep", "search", "ripgrep", "kb_search", "todo_manage":
		return RiskLow, "Operasi baca/inspeksi aman (read-only)"

	case "write", "write_file", "edit", "edit_file", "patch", "apply_diff",
		"create_file", "replace", "multi_edit":
		if mount.IsPolicyConfigRel(normTarget) {
			return RiskHigh, "Perubahan kebijakan mount/ignore (" + normTarget + ") memerlukan persetujuan"
		}
		// PRD §3.6: Writing to temporary .tmp cache files inside workspace is Low Risk (Auto-Approve)
		if isSafeTempFile(normTarget) {
			return RiskLow, "Penulisan file cache temporer (.tmp) disetujui otomatis oleh Main Agent"
		}
		if isDependencyManifest(normTarget) {
			return RiskHigh, "Perubahan file dependensi kritis (" + normTarget + ")"
		}
		return RiskHigh, "Modifikasi file di kode sumber (" + normTarget + ")"

	case "delete", "delete_file", "remove", "remove_file", "rm", "unlink":
		return RiskHigh, "Penghapusan file permanen (" + normTarget + ")"

	case "bash", "sh", "shell", "exec", "/exec", "run_command", "command", "terminal":
		return RiskHigh, "Eksekusi perintah shell memerlukan persetujuan (" + normTarget + ")"

	default:
		if strings.HasPrefix(normTool, "mcp_") {
			return RiskHigh, "Eksekusi external MCP tool '" + toolName + "' memerlukan persetujuan"
		}
		if normTool == "" {
			return RiskHigh, "Aksi tidak dikenal memerlukan persetujuan manual"
		}
		return RiskHigh, "Eksekusi tool '" + toolName + "' memerlukan persetujuan"
	}
}

func isSafeTempFile(target string) bool {
	if target == "" {
		return false
	}
	slash := filepath.ToSlash(strings.TrimSpace(target))
	if strings.Contains(slash, "..") || strings.HasPrefix(slash, "/") {
		return false
	}
	return strings.HasSuffix(strings.ToLower(slash), ".tmp")
}

func isDependencyManifest(target string) bool {
	return mount.IsDependencyManifest(target)
}

// isSensitiveTarget reports whether target references credentials, keys, VCS internals,
// or Tether's SQLite state.
func isSensitiveTarget(target string) bool {
	if target == "" {
		return false
	}
	if _, ok := mount.MatchesBuiltinSecret(target); ok {
		return true
	}
	lower := strings.ToLower(filepath.ToSlash(strings.TrimSpace(target)))
	if strings.Contains(lower, "session.db") || strings.Contains(lower, "cache.db") ||
		lower == ".git" || strings.HasPrefix(lower, ".git/") || strings.Contains(lower, "/.git/") || strings.HasSuffix(lower, "/.git") ||
		lower == ".ssh" || strings.HasPrefix(lower, ".ssh/") || strings.Contains(lower, "/.ssh/") || strings.HasSuffix(lower, "/.ssh") ||
		lower == ".tether" || strings.HasPrefix(lower, ".tether/") || strings.Contains(lower, "/.tether/") || strings.HasSuffix(lower, "/.tether") {
		return true
	}
	return false
}

// EvaluateProposal builds a complete Proposal with automatic risk classification and diff previews.
func EvaluateProposal(agentName, toolName, target, diffPreview, fullDiff string) Proposal {
	risk, reason := ClassifyRisk(toolName, target)
	if strings.TrimSpace(agentName) == "" {
		agentName = "Coder"
	}
	if diffPreview == "" && fullDiff != "" {
		diffPreview = summarizeDiffPreview(fullDiff, 12)
	}
	return Proposal{
		AgentName:        agentName,
		ToolName:         toolName,
		Target:           target,
		Risk:             risk,
		Reason:           reason,
		DiffPreview:      diffPreview,
		FullDiff:         fullDiff,
		RequiresApproval: risk == RiskHigh,
	}
}

// summarizeDiffPreview extracts up to maxLines from fullDiff for compact box rendering.
func summarizeDiffPreview(fullDiff string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 10
	}
	lines := strings.Split(strings.TrimRight(fullDiff, "\n"), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	kept := append([]string{}, lines[:maxLines]...)
	kept = append(kept, "... (gunakan [Lihat Diff Lengkap] untuk melihat seluruh perubahan)")
	return strings.Join(kept, "\n")
}

// IsReadOnlyCommand reports whether a shell command is a pure read-only
// inspection command (including piped/chained inspection commands, find without
// -exec/-delete, sed -n, read-only git, etc.) without mutative redirection or
// side effects.
func IsReadOnlyCommand(cmdStr string) (bool, string) {
	allSafe, hasReadOnly, hasValidation, label := analyzeShellCommand(cmdStr)
	if !allSafe || !hasReadOnly || hasValidation {
		return false, ""
	}
	return true, "Inspeksi read-only (" + label + ") disetujui otomatis oleh Main Agent (Tier-1 Low Risk)"
}

// IsValidationCommand reports whether a shell command only builds, tests, vets, or
// format-checks the project (e.g., go test/build/vet, gofmt -l, npm test,
// npx tsc --noEmit, cargo test/check/clippy, pytest, piped through head/tail/grep
// or with cd <subdir> && ...) without mutating files.
func IsValidationCommand(cmdStr string) (bool, string) {
	allSafe, _, hasValidation, label := analyzeShellCommand(cmdStr)
	if !allSafe || !hasValidation {
		return false, ""
	}
	return true, "Validation (" + label + ") auto-approved by Main Agent (Tier-1 Low Risk)"
}

// IsPlanArtifactTarget reports whether target is a safe documentation or plan
// artifact path inside workspaceRoot (.tether/PLAN.md, docs/, .agents/, or *.plan.md).
func IsPlanArtifactTarget(target, workspaceRoot string) bool {
	d := mount.NewEngine(workspaceRoot).AuthorizePath(target, mount.OpWrite, "plan")
	if !d.Allowed || d.IsDir || d.AccessMode == mount.AccessGuarded {
		return false
	}
	return !isDependencyManifest(d.RelPath)
}

// IsRoutineWorkspaceEdit reports whether toolName + target + content represents a routine,
// recoverable workspace file edit (not outside workspace, not symlink-escaped,
// not sensitive, not ignored/ro/guarded, not a dependency manifest/lockfile,
// not an executable script mutation, and free of credential/exfiltration payloads).
// When it returns false, the returned reason explains why interactive approval is required.
func IsRoutineWorkspaceEdit(toolName, target, content, workspaceRoot string) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write", "write_file", "write_to_file", "edit", "edit_file",
		"replace_file_content", "multi_replace_file_content",
		"create_file", "replace", "multi_edit", "patch", "apply_diff":
	default:
		return false, ""
	}
	if strings.TrimSpace(target) == "" {
		return false, ""
	}
	if isDependencyManifest(target) {
		return false, "Perubahan file dependensi kritis (" + strings.TrimSpace(target) + ") memerlukan persetujuan"
	}
	d := mount.NewEngine(workspaceRoot).AuthorizePath(target, mount.OpWrite, "code")
	if !d.Allowed || d.IsDir {
		return false, d.Reason
	}
	if d.AccessMode == mount.AccessGuarded {
		return false, "File guarded (" + d.RelPath + ") memerlukan persetujuan"
	}
	if isDependencyManifest(d.RelPath) {
		return false, "Perubahan file dependensi kritis (" + d.RelPath + ") memerlukan persetujuan"
	}

	// Gate 1: Executable script extension or shebang (#!), unless target already exists
	// in workspace and its content is completely unchanged.
	ext := strings.ToLower(filepath.Ext(d.RelPath))
	hasShebang := strings.HasPrefix(strings.TrimLeft(content, "\xef\xbb\xbf"), "#!")
	if executableWriteExtensions[ext] || hasShebang {
		if !isUnchangedExistingFile(d.CanonicalPath, content) {
			return false, "Write ke file executable (" + d.RelPath + ") memerlukan persetujuan"
		}
	}

	// Gate 2: Content heuristic on the first 256 KiB.
	if reason := inspectWriteContent(d.RelPath, content); reason != "" {
		return false, reason
	}

	return true, "Routine workspace edit (" + d.RelPath + ") auto-approved (undoable via /undo)"
}

func isUnchangedExistingFile(canonicalPath, newContent string) bool {
	if canonicalPath == "" || newContent == "" {
		return false
	}
	info, err := os.Stat(canonicalPath)
	if err != nil || info.IsDir() || info.Size() != int64(len(newContent)) {
		return false
	}
	existing, err := os.ReadFile(canonicalPath)
	if err != nil {
		return false
	}
	return string(existing) == newContent
}

func inspectWriteContent(relPath, content string) string {
	if content == "" {
		return ""
	}
	scan := content
	if len(scan) > maxContentScanBytes {
		scan = scan[:maxContentScanBytes]
	}

	switch {
	case reAWSAccessKey.MatchString(scan):
		return "Konten mengandung pola credential (AWS access key) — persetujuan diperlukan"
	case reGitHubToken.MatchString(scan):
		return "Konten mengandung pola credential (GitHub token) — persetujuan diperlukan"
	case reOpenAISecret.MatchString(scan):
		return "Konten mengandung pola credential (API secret key) — persetujuan diperlukan"
	case reSlackToken.MatchString(scan):
		return "Konten mengandung pola credential (Slack token) — persetujuan diperlukan"
	case rePEMPrivateKey.MatchString(scan):
		return "Konten mengandung pola credential (private key) — persetujuan diperlukan"
	}

	if matches := reCredentialURL.FindAllStringSubmatch(scan, 8); len(matches) > 0 {
		for _, m := range matches {
			if len(m) >= 2 && !isLoopbackHost(m[1]) {
				return "Konten mengandung URL berpotensi eksfiltrasi credential (" + m[1] + ") — persetujuan diperlukan"
			}
		}
	}

	// Generic password/secret/token literal assignment: exempt test/fixture/doc paths
	// to avoid prompt fatigue while catching production config/code leaks (e.g. config/app.yaml).
	if !isGenericSecretExemptPath(relPath) && reGenericSecret.MatchString(scan) {
		return "Konten mengandung pola credential (hardcoded secret/password) — persetujuan diperlukan"
	}

	return ""
}

func isLoopbackHost(hostPort string) bool {
	h := strings.ToLower(strings.TrimSpace(hostPort))
	if at := strings.LastIndexByte(h, '@'); at >= 0 {
		h = h[at+1:]
	}
	if strings.HasPrefix(h, "[") {
		if end := strings.IndexByte(h, ']'); end > 0 {
			h = h[1:end]
		}
	} else if colon := strings.IndexByte(h, ':'); colon >= 0 {
		h = h[:colon]
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0"
}

func isGenericSecretExemptPath(relPath string) bool {
	slash := strings.ToLower(filepath.ToSlash(strings.TrimSpace(relPath)))
	base := filepath.Base(slash)
	if strings.HasSuffix(base, ".md") ||
		strings.HasSuffix(base, "_test.go") ||
		strings.HasSuffix(base, ".test.ts") ||
		strings.HasSuffix(base, ".spec.ts") ||
		strings.HasSuffix(base, ".test.js") ||
		strings.HasSuffix(base, ".spec.js") {
		return true
	}
	for _, seg := range strings.Split(slash, "/") {
		switch seg {
		case "test", "tests", "__tests__", "fixtures", "testdata", "docs":
			return true
		}
	}
	return false
}

// IsNonCriticalTool reports whether a tool invocation is non-critical in the active
// governance mode ("code", "plan", or "review") and safe to execute in one step
// without interrupting the user for interactive approval.
// Optional extra[0] supplies the write content payload for Gate 1 & Gate 2 inspection.
func IsNonCriticalTool(mode, toolName, target, command, workspaceRoot string, extra ...string) (bool, string) {
	var content string
	if len(extra) > 0 {
		content = extra[0]
	}
	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "" {
		normMode = "code"
	}
	normTool := strings.ToLower(strings.TrimSpace(toolName))

	switch normTool {
	case "bash", "sh", "shell", "exec", "/exec", "run_command", "command", "terminal":
		cmd := strings.TrimSpace(command)
		if cmd == "" {
			cmd = strings.TrimSpace(target)
		}
		if ok, _ := CheckShellCommand(cmd, workspaceRoot); !ok {
			return false, ""
		}
		if ok, reason := IsReadOnlyCommand(cmd); ok {
			return true, reason
		}
		if ok, reason := IsValidationCommand(cmd); ok {
			return true, reason
		}
		return false, ""

	case "read", "/read", "read_file", "view_file", "list", "list_dir", "list_files":
		trimmedTarget := strings.TrimSpace(target)
		if (normTool == "list" || normTool == "list_dir" || normTool == "list_files") &&
			(trimmedTarget == "" || trimmedTarget == ".") {
			return true, "Operasi baca/inspeksi aman (read-only)"
		}
		d := mount.NewEngine(workspaceRoot).AuthorizePath(trimmedTarget, mount.OpRead, normMode)
		if !d.Allowed {
			return false, ""
		}
		return true, "Operasi baca/inspeksi aman (read-only)"

	case "glob", "grep", "search", "ripgrep":
		if isSensitiveTarget(target) {
			return false, ""
		}
		trimmedTarget := strings.TrimSpace(target)
		if strings.Contains(trimmedTarget, "..") || filepath.IsAbs(trimmedTarget) || strings.HasPrefix(trimmedTarget, "./") {
			if d := mount.NewEngine(workspaceRoot).AuthorizePath(trimmedTarget, mount.OpRead, normMode); !d.Allowed {
				return false, ""
			}
		}
		return true, "Operasi baca/inspeksi aman (read-only)"

	case "kb_search", "todo_manage":
		if isSensitiveTarget(target) {
			return false, ""
		}
		return true, "Operasi baca/inspeksi aman (read-only)"

	case "write", "write_file", "write_to_file", "edit", "edit_file",
		"replace_file_content", "multi_replace_file_content",
		"create_file", "replace", "multi_edit", "patch", "apply_diff":
		switch normMode {
		case "review":
			return false, ""
		case "plan":
			if !IsPlanArtifactTarget(target, workspaceRoot) {
				return false, ""
			}
			return true, "Plan artifact write (" + target + ") auto-approved in PLAN mode"
		default: // "code"
			return IsRoutineWorkspaceEdit(normTool, target, content, workspaceRoot)
		}

	default:
		return false, ""
	}
}
