package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// TurnActivity describes what the agent is concretely doing right now so CLI/TUI/Web UI
// can show live action telemetry, real AI dispatch context, and trigger stall warnings.
type TurnActivity struct {
	Phase          string `json:"phase"`                      // idle | waiting_key | calling_llm | streaming | executing_tool | awaiting_approval | condensing | waiting_crew
	Detail         string `json:"detail,omitempty"`           // human-readable action, e.g. "Reading internal/webui/api.go"
	Tool           string `json:"tool,omitempty"`             // active tool name when executing_tool / awaiting_approval
	Provider       string `json:"provider,omitempty"`         // active LLM provider, e.g. "deepseek"
	Model          string `json:"model,omitempty"`            // active LLM model, e.g. "deepseek-chat"
	Step           int    `json:"step,omitempty"`             // 1-based step counter within active turn
	MessageCount   int    `json:"message_count,omitempty"`    // message count dispatched to LLM server
	EstTokens      int    `json:"est_tokens,omitempty"`       // estimated context tokens dispatched to LLM server
	PromptPreview  string `json:"prompt_preview,omitempty"`   // sanitized summary of what is actually sent to the AI server
	Channel        string `json:"channel,omitempty"`          // "chat" | "background" | "crew"
	StartedAt      int64  `json:"started_at,omitempty"`       // unix ms when current phase began
	LastActivityAt int64  `json:"last_activity_at,omitempty"` // unix ms of most recent progress/chunk/action
}

type dispatchActivityMeta struct {
	Provider      string
	Model         string
	Step          int
	MessageCount  int
	EstTokens     int
	PromptPreview string
	Channel       string
}

// StuckError is a structured guardrail error returned when the agent repeats identical
// tool calls, identical failing calls, identical tool batches, or an oscillating A->B->A->B
// cycle without progress. Interactive callers inspect IsResumablePause() to treat it as
// a non-blocking warning checkpoint rather than a fatal error; non-interactive callers
// (one-shot CLI, hooks, Crew workers) still receive a standard error.
type StuckError struct {
	Kind      string // tool_repeat | error_repeat | total_repeat | batch_repeat | cycle_repeat
	Tool      string
	ArgsBrief string
	Repeat    int
	Signature string
	Resumable bool
	Hint      string
}

func (e *StuckError) Error() string {
	if e == nil {
		return "stuck_detection: aborted"
	}
	verb := "aborted"
	if e.Resumable {
		verb = "paused"
	}
	switch e.Kind {
	case "batch_repeat":
		return fmt.Sprintf("stuck_detection: %s after %d identical tool-batch repetitions", verb, e.Repeat)
	case "cycle_repeat":
		if e.Tool != "" {
			return fmt.Sprintf("stuck_detection: %s after repeating oscillating tool cycle (%d×) involving %s", verb, e.Repeat, e.Tool)
		}
		return fmt.Sprintf("stuck_detection: %s after repeating oscillating tool cycle (%d×)", verb, e.Repeat)
	case "family_spin":
		if e.ArgsBrief != "" {
			return fmt.Sprintf("stuck_detection: %s after %d repetitive %s calls on the same command family (%s)", verb, e.Repeat, e.Tool, e.ArgsBrief)
		}
		return fmt.Sprintf("stuck_detection: %s after %d repetitive %s calls on the same command family", verb, e.Repeat, e.Tool)
	case "output_stagnation":
		return fmt.Sprintf("stuck_detection: %s after %d consecutive tool calls returned identical trivial output without edits", verb, e.Repeat)
	default:
		if e.ArgsBrief != "" {
			return fmt.Sprintf("stuck_detection: %s after %d identical repetitions of %s (%s)", verb, e.Repeat, e.Tool, e.ArgsBrief)
		}
		return fmt.Sprintf("stuck_detection: %s after %d identical repetitions of %s", verb, e.Repeat, e.Tool)
	}
}

// IsResumablePause allows decoupled UI packages (such as internal/tui) to recognize
// non-blocking pause errors via errors.As without importing internal/harness.
func (e *StuckError) IsResumablePause() bool {
	return e != nil && e.Resumable
}

// PauseHint returns the user-facing recovery guidance for interactive UIs.
func (e *StuckError) PauseHint() string {
	if e == nil {
		return ""
	}
	return e.Hint
}

var (
	reBearerSecret = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._\-+/=]{8,}`)
	reSkSecret     = regexp.MustCompile(`\b(?:sk|ghp|gho|glpat|xoxb|xoxp|AIza)[A-Za-z0-9_\-]{10,}`)
	reEnvSecret    = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:API_KEY|SECRET|TOKEN|PASSWORD|PASSWD|AUTH)[A-Z0-9_]*)\s*=\s*([^\s"'` + "`" + `;]+)`)
	reJSONSecret   = regexp.MustCompile(`(?i)("(?:api_key|apikey|secret|token|password|authorization)"\s*:\s*")([^"]+)(")`)
)

// SanitizeBriefText flattens whitespace, redacts common inline secret patterns,
// and truncates cleanly by rune count (UTF-8 safe) for diagnostics and UI banners.
func SanitizeBriefText(raw string, maxRunes int) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if s == "" {
		return ""
	}
	s = reBearerSecret.ReplaceAllString(s, "Bearer [REDACTED]")
	s = reSkSecret.ReplaceAllString(s, "[REDACTED]")
	s = reEnvSecret.ReplaceAllString(s, "$1=[REDACTED]")
	s = reJSONSecret.ReplaceAllString(s, `${1}[REDACTED]${3}`)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// detectOscillationCycle detects repeating period-2 through period-12 step-signature
// cycles at the tail of history where not all elements in the cycle are identical.
// Returns (period, cycleCount) where cycleCount >= 2 means at least 2 full consecutive cycles matched.
func detectOscillationCycle(history []string) (int, int) {
	n := len(history)
	for p := 2; p <= 12; p++ {
		if n < p*2 {
			continue
		}
		unit := history[n-p:]
		allSame := true
		for i := 1; i < p; i++ {
			if unit[i] != unit[0] {
				allSame = false
				break
			}
		}
		if allSame || unit[0] == "" {
			continue
		}
		cycles := 1
		for pos := n - 2*p; pos >= 0; pos -= p {
			match := true
			for i := 0; i < p; i++ {
				if history[pos+i] != unit[i] {
					match = false
					break
				}
			}
			if !match {
				break
			}
			cycles++
		}
		if cycles >= 2 {
			return p, cycles
		}
	}
	return 0, 0
}

// commandFamilySignature extracts a coarse normalized base command stem for piped shell commands
// (everything before the first unquoted single `|`, ignoring `||`), so micro-verification loops like
// `grep -rn "Fn" -A 14 repo.go | grep -c "token1"`, `... | grep -c "token2"` share one family key.
func commandFamilySignature(name, rawArgs string) string {
	if name != "run_command" {
		return ""
	}
	var p struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawArgs)), &p); err != nil {
		return ""
	}
	cmd := strings.TrimSpace(p.Command)
	if cmd == "" {
		return ""
	}
	pipeIdx := firstUnquotedSinglePipe(cmd)
	if pipeIdx <= 0 {
		return ""
	}
	stem := strings.Join(strings.Fields(strings.TrimSpace(cmd[:pipeIdx])), " ")
	if stem == "" {
		return ""
	}
	return "run_command:" + stem
}

func firstUnquotedSinglePipe(s string) int {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && !inSingle {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if !inSingle && !inDouble && c == '|' {
			// Skip logical OR `||`
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

// FormatToolActivity returns a concise, secret-redacted human description of a tool call
// for live activity telemetry in Web UI and TUI.
func FormatToolActivity(name string, args map[string]any) string {
	strArg := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return SanitizeBriefText(v, 72)
			}
		}
		return ""
	}
	switch name {
	case "read_file":
		if p := strArg("path"); p != "" {
			return "Reading " + p
		}
		return "Reading file"
	case "edit_file":
		if p := strArg("path"); p != "" {
			return "Editing " + p
		}
		return "Editing file"
	case "write_file":
		if p := strArg("path"); p != "" {
			return "Writing " + p
		}
		return "Writing file"
	case "glob":
		if pat := strArg("pattern"); pat != "" {
			return "Finding " + pat
		}
		return "Listing files"
	case "grep":
		if pat := strArg("pattern", "query"); pat != "" {
			return fmt.Sprintf("Searching %q", pat)
		}
		return "Searching codebase"
	case "run_command":
		if cmd := strArg("command"); cmd != "" {
			return "Running $ " + cmd
		}
		return "Running command"
	case "kb_search":
		if q := strArg("query"); q != "" {
			return fmt.Sprintf("Searching docs %q", q)
		}
		return "Searching knowledge base"
	case "todo_manage":
		if act := strArg("action"); act != "" {
			return "Updating todos (" + act + ")"
		}
		return "Updating todos"
	case "mode_set":
		if m := strArg("mode"); m != "" {
			return "Switching mode to " + m
		}
		return "Switching mode"
	case "decision_add":
		if t := strArg("topic"); t != "" {
			return "Recording decision [" + t + "]"
		}
		return "Recording decision"
	case "crew_create":
		if n := strArg("name"); n != "" {
			return "Spawning Crew [" + n + "]"
		}
		return "Spawning Crew worker"
	case "crew_message":
		if id := strArg("crew_id"); id != "" {
			return "Messaging Crew " + id
		}
		return "Messaging Crew"
	case "crew_close":
		return "Closing Crew session"
	default:
		if strings.HasPrefix(name, "mcp_") {
			return "Calling " + name
		}
		return "Running " + name
	}
}

func (r *Runner) emitActivity(phase, detail, tool string) {
	r.emitActivityWithMeta(phase, detail, tool, dispatchActivityMeta{})
}

func (r *Runner) emitActivityWithMeta(phase, detail, tool string, meta dispatchActivityMeta) {
	if r == nil {
		return
	}
	now := time.Now().UnixMilli()
	r.mu.Lock()
	started := r.activityStartedAt
	if phase != r.activityPhase || detail != r.activityDetail || started == 0 {
		started = now
		r.activityPhase = phase
		r.activityDetail = detail
		r.activityStartedAt = started
	}
	r.lastActivityAt = now
	if meta.Provider == "" {
		meta.Provider = r.cfg.Provider
	}
	if meta.Model == "" {
		meta.Model = r.cfg.Model
	}
	if meta.Channel == "" {
		if r.crewID != "" {
			meta.Channel = "crew"
		} else if phase == "condensing" || phase == "waiting_key" {
			meta.Channel = "background"
		} else {
			meta.Channel = "chat"
		}
	}
	cb := r.onEvent
	r.mu.Unlock()

	if cb == nil {
		return
	}
	act := TurnActivity{
		Phase:          phase,
		Detail:         detail,
		Tool:           tool,
		Provider:       meta.Provider,
		Model:          meta.Model,
		Step:           meta.Step,
		MessageCount:   meta.MessageCount,
		EstTokens:      meta.EstTokens,
		PromptPreview:  SanitizeBriefText(meta.PromptPreview, 180),
		Channel:        meta.Channel,
		StartedAt:      started,
		LastActivityAt: now,
	}
	b, err := json.Marshal(act)
	if err != nil {
		return
	}
	cb("turn.activity", string(b))
}

func (r *Runner) resetStuckStreakLocked() {
	r.stuckStreakCount = 0
	r.lastStuckSig = ""
}

func (r *Runner) buildStuckPause(
	kind, tool, rawArgs, sig string,
	repeat int,
	messages []chatMessage,
	out io.Writer,
	onDelta func(kind, text string),
) *StuckError {
	argsBrief := SanitizeBriefText(rawArgs, 120)

	r.mu.Lock()
	r.history = messages
	isCrew := r.crewID != ""
	if sig != "" && sig == r.lastStuckSig {
		r.stuckStreakCount++
	} else {
		r.lastStuckSig = sig
		r.stuckStreakCount = 1
	}
	streak := r.stuckStreakCount
	r.mu.Unlock()

	resumable := !isCrew
	var hint string
	switch {
	case !resumable:
		hint = "Crew worker stopped cleanly and released file leases after repeating without progress."
	case streak >= 2:
		hint = fmt.Sprintf("Peringatan: loop yang sama sudah berulang %d×. Disarankan beri arahan baru yang lebih spesifik daripada sekadar 'continue'.", streak)
	default:
		hint = "Ketik 'continue' untuk melanjutkan dengan strategi berbeda, atau beri arahan baru."
	}

	se := &StuckError{
		Kind:      kind,
		Tool:      tool,
		ArgsBrief: argsBrief,
		Repeat:    repeat,
		Signature: sig,
		Resumable: resumable,
		Hint:      hint,
	}

	// Queue corrective nudge via Runner's KV-cache-safe pendingTailNotices rather than
	// mutating r.history directly, preserving clean tool-outcome tails and cache prefixes.
	if resumable {
		nudgeTarget := tool
		if argsBrief != "" {
			nudgeTarget = fmt.Sprintf("%s (%s)", tool, argsBrief)
		}
		if nudgeTarget == "" {
			nudgeTarget = "the same tool batch"
		}
		r.QueueTailNotice(fmt.Sprintf(
			"Previous turn paused because you repeated %s (%d×) without progress. Do NOT repeat the exact same call or arguments. Inspect the last error/output, change strategy, fix the root cause, or ask the user a specific question.",
			nudgeTarget, repeat,
		))
	}

	r.emitNotice("stuck_detection", se.Error(), out, onDelta)
	return se
}
