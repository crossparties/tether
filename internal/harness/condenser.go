package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/crossparties/tether/internal/core"
)

const (
	defaultCondenseRatio         = 0.72
	defaultCondenseMaxEvents     = 160
	defaultCondenseEventMinRatio = 0.35
	defaultCondenseKeepTail      = 4
)

// CondenserConfig controls EpisodicCondenser's dual-threshold triggers.
type CondenserConfig struct {
	ContextWindowTokens int
	ThresholdRatio      float64
	MaxEvents           int
	ExplicitMaxEvents   bool
	KeepTailMessages    int
}

// CondenseResult reports whether condensation occurred and what span was replaced.
type CondenseResult struct {
	Condensed      bool   `json:"condensed"`
	Reason         string `json:"reason,omitempty"`
	CondensedCount int    `json:"condensed_count"`
	RemainingCount int    `json:"remaining_count"`
	Summary        string `json:"summary,omitempty"`
}

func (r *Runner) condenserConfig() CondenserConfig {
	r.mu.RLock()
	cfgCtx := r.cfg.ContextWindow
	cfgRatio := r.cfg.CondenseRatio
	cfgMaxEv := r.cfg.CondenseMaxEvents
	eng := r.engine
	r.mu.RUnlock()

	cc := CondenserConfig{
		ContextWindowTokens: defaultContextWindowTokens,
		ThresholdRatio:      defaultCondenseRatio,
		MaxEvents:           defaultCondenseMaxEvents,
		KeepTailMessages:    defaultCondenseKeepTail,
	}
	if cfgCtx > 0 {
		cc.ContextWindowTokens = cfgCtx
	} else if eng != nil {
		if v, err := eng.GetProjectSetting("context_window"); err == nil && v != "" {
			if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
				cc.ContextWindowTokens = n
			}
		}
	}
	if cfgRatio > 0 && cfgRatio <= 1.0 {
		cc.ThresholdRatio = cfgRatio
	} else if eng != nil {
		if v, err := eng.GetProjectSetting("condense_threshold_ratio"); err == nil && v != "" {
			if f, perr := strconv.ParseFloat(v, 64); perr == nil && f > 0 && f <= 1.0 {
				cc.ThresholdRatio = f
			}
		}
	}
	if cfgMaxEv > 0 {
		cc.MaxEvents = cfgMaxEv
		cc.ExplicitMaxEvents = true
	} else if eng != nil {
		if v, err := eng.GetProjectSetting("condense_max_events"); err == nil && v != "" {
			if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
				cc.MaxEvents = n
				cc.ExplicitMaxEvents = true
			}
		}
	}
	return cc
}

// EstimateMessagesTokens approximates total token footprint across messages.
func EstimateMessagesTokens(messages []chatMessage) int {
	total := 0
	for _, m := range messages {
		chars := len(m.Content) + len(m.ReasoningContent) + len(m.Role) + len(m.ToolCallID)
		for _, tc := range m.ToolCalls {
			chars += len(tc.Function.Name) + len(tc.Function.Arguments) + len(tc.ID)
		}
		total += (chars+3)/4 + 4
	}
	return total
}

// ShouldCondense checks the dual-threshold trigger:
// estimated_tokens >= ratio * context_window OR event_count >= max_events.
func (r *Runner) ShouldCondense(messages []chatMessage) (bool, string) {
	if len(messages) <= 2 {
		return false, ""
	}
	cc := r.condenserConfig()
	estTokens := EstimateMessagesTokens(messages)
	tokLimit := int(float64(cc.ContextWindowTokens) * cc.ThresholdRatio)
	eventCount := len(messages)
	if messages[0].Role == "system" {
		eventCount--
	}
	if tokLimit > 0 && estTokens >= tokLimit {
		return true, fmt.Sprintf("estimated_tokens=%d >= %.2f*%d (%d)", estTokens, cc.ThresholdRatio, cc.ContextWindowTokens, tokLimit)
	}
	if cc.MaxEvents > 0 && eventCount >= cc.MaxEvents {
		minTokForEvent := int(float64(cc.ContextWindowTokens) * defaultCondenseEventMinRatio)
		if cc.ExplicitMaxEvents || minTokForEvent <= 0 || estTokens >= minTokForEvent {
			return true, fmt.Sprintf("event_count=%d >= max_events=%d", eventCount, cc.MaxEvents)
		}
	}
	return false, ""
}

// ShouldCondenseMidTurn checks whether an active multi-step turn needs mid-turn
// condensation. Token pressure (72%) is the primary trigger; the event-count safety
// net avoids wiping out active investigations and KV-cache prefixes while token pressure is low.
func (r *Runner) ShouldCondenseMidTurn(messages []chatMessage) (bool, string) {
	if len(messages) <= 2 {
		return false, ""
	}
	cc := r.condenserConfig()
	estTokens := EstimateMessagesTokens(messages)
	tokLimit := int(float64(cc.ContextWindowTokens) * cc.ThresholdRatio)
	eventCount := len(messages)
	if messages[0].Role == "system" {
		eventCount--
	}
	if tokLimit > 0 && estTokens >= tokLimit {
		return true, fmt.Sprintf("estimated_tokens=%d >= %.2f*%d (%d)", estTokens, cc.ThresholdRatio, cc.ContextWindowTokens, tokLimit)
	}
	midTurnMaxEvents := max(cc.MaxEvents*2, 240)
	if cc.MaxEvents > 0 && eventCount >= midTurnMaxEvents {
		minTokForEvent := int(float64(cc.ContextWindowTokens) * defaultCondenseEventMinRatio)
		if cc.ExplicitMaxEvents || minTokForEvent <= 0 || estTokens >= minTokForEvent {
			return true, fmt.Sprintf("event_count=%d >= mid_turn_max_events=%d", eventCount, midTurnMaxEvents)
		}
	}
	return false, ""
}

// CondenseHistory summarizes older conversation events into the 5 mandatory
// slots (using usage_id: "condenser"), persists the condensation event BEFORE
// mutating state, and atomically replaces the condensed span while keeping
// Tier 0-3 messages[0] completely immutable.
func (r *Runner) CondenseHistory(ctx context.Context, force bool) (CondenseResult, error) {
	r.mu.RLock()
	snapshot := make([]chatMessage, len(r.history))
	copy(snapshot, r.history)
	r.mu.RUnlock()

	condensed, res, err := r.condenseMessagesWithOptions(ctx, snapshot, force, false)
	if err != nil || !res.Condensed {
		return res, err
	}

	r.mu.Lock()
	r.history = condensed
	r.invalidateCondensedFileHashesLocked(condensed)
	r.mu.Unlock()
	return res, nil
}

func (r *Runner) condenseMessages(ctx context.Context, messages []chatMessage, force bool) ([]chatMessage, CondenseResult, error) {
	return r.condenseMessagesWithOptions(ctx, messages, force, false)
}

func (r *Runner) condenseMessagesWithOptions(ctx context.Context, messages []chatMessage, force bool, excludeTrailingFromCheckpoint bool) ([]chatMessage, CondenseResult, error) {
	if len(messages) <= 2 {
		return messages, CondenseResult{}, nil
	}
	reason := "manual /compact"
	if !force {
		ok, why := r.ShouldCondense(messages)
		if !ok {
			return messages, CondenseResult{}, nil
		}
		reason = why
	} else if ok, why := r.ShouldCondenseMidTurn(messages); ok {
		reason = why
	} else if ok, why := r.ShouldCondense(messages); ok {
		reason = why
	}

	cc := r.condenserConfig()
	keepTail := cc.KeepTailMessages
	if len(messages) > 20 && keepTail < 12 {
		keepTail = 12
	}
	splitIdx := findSafeCondenseSplit(messages, keepTail)
	if splitIdx <= 1 || (splitIdx == 2 && isEpisodicSummaryMsg(messages[1])) {
		return messages, CondenseResult{}, nil
	}

	head := messages[0]
	oldSpan := messages[1:splitIdx]
	tailSpan := messages[splitIdx:]

	summary := r.summarizeSpanWithCondenser(ctx, oldSpan)

	// If tailSpan has no user message (mid-turn condensation), preserve the latest
	// non-summary user prompt inside the summary header so the agent never loses the active goal.
	tailHasUser := false
	for _, m := range tailSpan {
		if m.Role == "user" && !isEpisodicSummaryMsg(m) {
			tailHasUser = true
			break
		}
	}
	var activeGoalHeader string
	if !tailHasUser {
		for i := len(oldSpan) - 1; i >= 0; i-- {
			if oldSpan[i].Role == "user" && !isEpisodicSummaryMsg(oldSpan[i]) && strings.TrimSpace(oldSpan[i].Content) != "" {
				activeGoalHeader = "Active User Request (check the summary below; do NOT re-read already inspected files — synthesize and answer directly if findings are sufficient):\n" +
					clipTextRunes(strings.TrimSpace(oldSpan[i].Content), 500) + "\n\n"
				break
			}
		}
	}

	var inspectedFooter string
	if inspected := collectInspectedFiles(oldSpan); len(inspected) > 0 {
		inspectedFooter = "\n\nAlready Inspected Files (verified — do NOT re-read unless modified): " + strings.Join(inspected, ", ")
	}

	summaryMsg := chatMessage{
		Role:    "user",
		Content: "[Episodic Condensation Summary]\n" + activeGoalHeader + summary + inspectedFooter,
	}
	out := make([]chatMessage, 0, 2+len(tailSpan))
	out = append(out, head, summaryMsg)
	out = append(out, tailSpan...)

	// Persist exactly one authoritative condensation checkpoint BEFORE returning.
	// On pre-turn condensation (before userMsg is persisted), exclude the trailing
	// unpersisted userMsg so LoadThread replays it from its subsequent event without duplication.
	checkpointHistory := compactCheckpointTailToolBlobs(out)
	if excludeTrailingFromCheckpoint && len(checkpointHistory) > 2 {
		checkpointHistory = checkpointHistory[:len(checkpointHistory)-1]
	}
	if err := r.persistCondensationCheckpoint(checkpointHistory, clipTextRunes(summary, 600), reason, len(oldSpan)); err != nil {
		return messages, CondenseResult{}, fmt.Errorf("persist condensation event: %w", err)
	}

	r.mu.Lock()
	r.condenseEpoch++
	r.mu.Unlock()
	r.persistRuntimeState(0)

	res := CondenseResult{
		Condensed:      true,
		Reason:         reason,
		CondensedCount: len(oldSpan),
		RemainingCount: len(out),
		Summary:        summary,
	}
	if payload, merr := json.Marshal(res); merr == nil {
		r.notifyEvent("condenser.ran", string(payload))
	}
	return out, res, nil
}

func isEpisodicSummaryMsg(m chatMessage) bool {
	return m.Role == "user" && strings.HasPrefix(m.Content, "[Episodic Condensation Summary]")
}

// condensationCheckpointPayload is the JSON body of a role="condensation" event.
// Summary/Reason/CondensedCount are the human-facing fields consumed by the UI;
// Messages is the authoritative post-condensation history used by LoadThread.
type condensationCheckpointPayload struct {
	Reason         string        `json:"reason"`
	CondensedCount int           `json:"condensed_count"`
	Summary        string        `json:"summary"`
	Messages       []chatMessage `json:"messages,omitempty"`
}

// persistCondensationCheckpoint stores the post-condensation history as a single
// condensation event. The payload is written verbatim (no middle-truncation) so the
// restored context is byte-identical to what the model saw after condensing.
func (r *Runner) persistCondensationCheckpoint(history []chatMessage, summary, reason string, condensedCount int) error {
	r.mu.RLock()
	eng := r.engine
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	r.mu.RUnlock()
	if eng == nil || threadID == "" {
		return nil
	}
	payload, err := json.Marshal(condensationCheckpointPayload{
		Reason:         reason,
		CondensedCount: condensedCount,
		Summary:        summary,
		Messages:       history,
	})
	if err != nil {
		return err
	}
	_, err = eng.AppendThreadEvent(core.ConversationEvent{
		ThreadID:    threadID,
		CrewID:      crewID,
		Role:        "condensation",
		UsageID:     "condenser",
		PayloadJSON: string(payload),
		TokenEst:    EstimateMessagesTokens(history),
	})
	return err
}

// findSafeCondenseSplit chooses an index >= 2 in messages so messages[1:splitIdx]
// can be condensed without splitting any assistant(tool_calls) from its tool responses
// or infinitely re-condensing an existing 1-message summary.
func findSafeCondenseSplit(messages []chatMessage, keepTail int) int {
	if keepTail < 2 {
		keepTail = 2
	}
	n := len(messages)
	if n <= 3 {
		return -1
	}
	minSplit := 2
	if isEpisodicSummaryMsg(messages[1]) {
		minSplit = 3
	}
	lastGroupStart := -1
	for i := n - 1; i >= minSplit; i-- {
		if messages[i].Role != "tool" {
			lastGroupStart = i
			break
		}
	}
	if lastGroupStart < minSplit {
		return -1
	}

	target := n - keepTail
	if target > lastGroupStart {
		target = lastGroupStart
	}

	// Prefer starting tail on a nearby user message boundary without walking all the way
	// back to the start of a long tool loop (which would condense only a few messages and
	// trigger an immediate second condensation on the next step).
	userSearchFloor := max(minSplit, target-keepTail)
	for i := target; i >= userSearchFloor; i-- {
		if messages[i].Role == "user" {
			return i
		}
	}
	// Fallback: any non-tool boundary at or before target so tool responses never orphan.
	for i := target; i >= minSplit; i-- {
		if messages[i].Role != "tool" {
			return i
		}
	}
	// Long single-turn tool loop: target landed before minSplit (e.g. messages[1] is already
	// a summary and messages[2] starts a huge tool chain). Advance forward past target while
	// preserving at least the latest assistant+tool group in tail.
	forwardStart := max(minSplit, target+1)
	for i := forwardStart; i <= lastGroupStart; i++ {
		if messages[i].Role == "user" {
			return i
		}
	}
	for i := forwardStart; i <= lastGroupStart; i++ {
		if messages[i].Role != "tool" {
			return i
		}
	}
	return -1
}

func (r *Runner) condenserMode() string {
	if r == nil || r.engine == nil {
		return "auto"
	}
	v, err := r.engine.GetProjectSetting("condenser_mode")
	if err != nil {
		return "auto"
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "deterministic":
		return "deterministic"
	case "llm":
		return "llm"
	default:
		return "auto"
	}
}

func isToolHeavySpan(span []chatMessage) bool {
	if len(span) == 0 {
		return false
	}
	toolEvents := 0
	for _, m := range span {
		if m.Role == "tool" || (m.Role == "assistant" && len(m.ToolCalls) > 0 && strings.TrimSpace(m.Content) == "") {
			toolEvents++
		}
	}
	return toolEvents*2 >= len(span)
}

func compactCheckpointTailToolBlobs(history []chatMessage) []chatMessage {
	if len(history) <= 4 {
		return history
	}
	out := make([]chatMessage, len(history))
	copy(out, history)
	// Keep messages[0..1] (system head + episodic summary) and the newest 2 messages untouched;
	// compress older raw tool payloads > 2KB so condensation checkpoints stay lean.
	cutoff := len(out) - 2
	for i := 2; i < cutoff; i++ {
		if out[i].Role == "tool" && len(out[i].Content) > 2048 {
			head := clipTextRunes(out[i].Content, 420)
			out[i].Content = fmt.Sprintf("%s\n... [checkpoint compacted %d tool bytes; original kept in conversation_events]", head, len(out[i].Content))
		}
	}
	return out
}

func (r *Runner) buildDBEnrichedCondenseSummary(oldSpan []chatMessage) string {
	base := buildDeterministicCondenseSummary(oldSpan)
	if r == nil || r.engine == nil {
		return base
	}
	r.mu.RLock()
	threadID := r.effectiveThreadIDLocked()
	r.mu.RUnlock()

	var extras []string
	if snaps, err := r.engine.ListTurnSnapshots(threadID, 12); err == nil && len(snaps) > 0 {
		seen := make(map[string]bool)
		var paths []string
		for _, sn := range snaps {
			if !seen[sn.RelPath] {
				seen[sn.RelPath] = true
				paths = append(paths, fmt.Sprintf("%s (%s +%d/-%d)", sn.RelPath, sn.State, sn.LinesAdded, sn.LinesRemoved))
			}
		}
		if len(paths) > 0 {
			extras = append(extras, "Tracked Snapshots: "+strings.Join(paths, ", "))
		}
	}
	if todos, err := r.engine.ListTodos(false); err == nil && len(todos) > 0 {
		var open []string
		for _, td := range todos {
			open = append(open, fmt.Sprintf("#%d %s", td.ID, clipTextRunes(td.Description, 80)))
			if len(open) >= 5 {
				break
			}
		}
		extras = append(extras, "Open Todos: "+strings.Join(open, "; "))
	}
	if len(extras) == 0 {
		return base
	}
	return base + "\n" + strings.Join(extras, "\n")
}

func (r *Runner) summarizeSpanWithCondenser(ctx context.Context, oldSpan []chatMessage) string {
	detSummary := r.buildDBEnrichedCondenseSummary(oldSpan)
	mode := r.condenserMode()
	if mode == "deterministic" || (mode == "auto" && isToolHeavySpan(oldSpan)) || !r.hasConfiguredProvider() {
		return detSummary
	}

	var transcript strings.Builder
	for _, m := range oldSpan {
		content := clipTextRunes(strings.TrimSpace(m.Content), 600)
		if len(m.ToolCalls) > 0 {
			var callsDesc []string
			for _, tc := range m.ToolCalls {
				args := clipTextRunes(strings.TrimSpace(tc.Function.Arguments), 160)
				if args != "" && args != "{}" {
					callsDesc = append(callsDesc, fmt.Sprintf("%s(%s)", tc.Function.Name, args))
				} else {
					callsDesc = append(callsDesc, tc.Function.Name)
				}
			}
			tcLine := "tool_calls: " + strings.Join(callsDesc, ", ")
			if content == "" {
				content = tcLine
			} else {
				content += "\n" + tcLine
			}
		}
		fmt.Fprintf(&transcript, "[%s] %s\n", m.Role, content)
	}

	condenseMsgs := []chatMessage{
		{
			Role: "system",
			Content: "Summarize the conversation span into EXACTLY these 5 numbered markdown sections:\n" +
				"1. Goal:\n2. Modified Files & Line State:\n3. Active Errors:\n4. Rejected/Undone Changes:\n5. Next Step:\n" +
				"Be factual and concise. Preserve discovered file paths, symbol names, and key audit findings so inspected files do not need to be re-read. Omit filler.",
		},
		{
			Role:    "user",
			Content: transcript.String(),
		},
	}

	msg, _, err := r.callAPIWithFailoverUsageID(ctx, "condenser", condenseMsgs, nil, nil, nil)
	if err != nil {
		return detSummary
	}
	candidate := strings.TrimSpace(msg.Content)
	if hasAllCondenserSlots(candidate) {
		return candidate
	}
	return detSummary
}

var mandatoryCondenserSlots = []string{
	"Goal",
	"Modified Files & Line State",
	"Active Errors",
	"Rejected/Undone Changes",
	"Next Step",
}

func hasAllCondenserSlots(s string) bool {
	low := strings.ToLower(s)
	for _, slot := range mandatoryCondenserSlots {
		if !strings.Contains(low, strings.ToLower(slot)) {
			return false
		}
	}
	return true
}

func buildDeterministicCondenseSummary(span []chatMessage) string {
	goal := "(none recorded)"
	var modifiedFiles []string
	seenFiles := make(map[string]bool)
	var activeErrors []string
	var rejectedOrUndone []string
	nextStep := "Continue active implementation and verification."

	for _, m := range span {
		trimmed := strings.TrimSpace(m.Content)
		if isEpisodicSummaryMsg(m) {
			// Carry forward inspected/modified context without letting prior
			// section headers ("4. Rejected/Undone Changes:") self-match.
			continue
		}
		if m.Role == "user" && goal == "(none recorded)" && trimmed != "" {
			firstLine := strings.Split(trimmed, "\n")[0]
			goal = clipTextRunes(firstLine, 180)
		}
		for _, tc := range m.ToolCalls {
			if tc.Function.Name == "write_file" || tc.Function.Name == "edit_file" {
				var p struct {
					Path string `json:"path"`
				}
				if json.Unmarshal([]byte(tc.Function.Arguments), &p) == nil && p.Path != "" && !seenFiles[p.Path] {
					seenFiles[p.Path] = true
					modifiedFiles = append(modifiedFiles, p.Path)
				}
			}
		}
		if m.Role == "tool" {
			if errLine := extractToolErrorSummaryLine(trimmed); errLine != "" {
				activeErrors = append(activeErrors, clipTextRunes(errLine, 140))
			}
		}
		low := strings.ToLower(trimmed)
		if strings.Contains(low, "rejected by the user") ||
			strings.Contains(low, "reverted changes") ||
			strings.Contains(low, "rolled back") ||
			(m.Role == "user" && (strings.Contains(low, "/undo") || strings.Contains(low, "undo"))) {
			rejectedOrUndone = append(rejectedOrUndone, clipTextRunes(strings.Split(trimmed, "\n")[0], 140))
		}
		if m.Role == "assistant" && trimmed != "" {
			nextStep = clipTextRunes(strings.Split(trimmed, "\n")[0], 160)
		}
	}

	sort.Strings(modifiedFiles)
	filesLine := "None"
	if len(modifiedFiles) > 0 {
		filesLine = strings.Join(modifiedFiles, ", ")
	}
	errLine := "None"
	if len(activeErrors) > 0 {
		if len(activeErrors) > 3 {
			activeErrors = activeErrors[len(activeErrors)-3:]
		}
		errLine = strings.Join(activeErrors, "; ")
	}
	rejLine := "None"
	if len(rejectedOrUndone) > 0 {
		if len(rejectedOrUndone) > 3 {
			rejectedOrUndone = rejectedOrUndone[len(rejectedOrUndone)-3:]
		}
		rejLine = strings.Join(rejectedOrUndone, "; ")
	}

	return fmt.Sprintf(
		"1. Goal: %s\n2. Modified Files & Line State: %s\n3. Active Errors: %s\n4. Rejected/Undone Changes: %s\n5. Next Step: %s",
		goal, filesLine, errLine, rejLine, nextStep,
	)
}

func extractToolErrorSummaryLine(raw string) string {
	if raw == "" {
		return ""
	}
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if i >= 24 {
			break
		}
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, "exit error:"),
			strings.HasPrefix(low, "denied by tether guard:"),
			strings.HasPrefix(low, "error executing tool"),
			strings.HasPrefix(low, "error:"),
			strings.HasPrefix(low, "fatal:"),
			strings.HasPrefix(low, "panic:"),
			strings.HasPrefix(low, "fail\t"),
			strings.HasPrefix(low, "fail "),
			strings.Contains(low, "syntaxerror:"),
			strings.Contains(low, "typeerror:"),
			strings.Contains(low, "referenceerror:"),
			strings.Contains(low, ": error ts"):
			return s
		}
	}
	return ""
}

func (r *Runner) invalidateCondensedFileHashesLocked(remaining []chatMessage) {
	if len(r.activeFileHashes) == 0 {
		return
	}
	var joined strings.Builder
	for _, m := range remaining {
		joined.WriteString(m.Content)
		joined.WriteByte('\n')
	}
	text := joined.String()
	for rel := range r.activeFileHashes {
		marker := fmt.Sprintf("<file path=%q>", rel)
		if !strings.Contains(text, marker) {
			delete(r.activeFileHashes, rel)
		}
	}
}

func (r *Runner) hasConfiguredProvider() bool {
	r.mu.RLock()
	prov := r.cfg.Provider
	key := r.cfg.APIKey
	url := r.cfg.BaseURL
	r.mu.RUnlock()
	if strings.EqualFold(prov, "ollama") {
		return url != "" && !strings.HasPrefix(url, "http://localhost:11434")
	}
	return strings.TrimSpace(key) != "" && strings.TrimSpace(url) != ""
}

const inspectedFilesPrefix = "Already Inspected Files (verified — do NOT re-read unless modified): "

func collectInspectedFiles(span []chatMessage) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	for _, m := range span {
		if isEpisodicSummaryMsg(m) {
			if _, rest, ok := strings.Cut(m.Content, inspectedFilesPrefix); ok {
				firstLine := strings.Split(rest, "\n")[0]
				for _, item := range strings.Split(firstLine, ",") {
					add(item)
				}
			}
		}
		for _, tc := range m.ToolCalls {
			switch tc.Function.Name {
			case "read_file", "grep":
				var p struct {
					Path string `json:"path"`
				}
				if json.Unmarshal([]byte(tc.Function.Arguments), &p) == nil {
					add(p.Path)
				}
			default:
				if strings.HasPrefix(tc.Function.Name, "mcp_") {
					var p struct {
						RelativePath string `json:"relative_path"`
						Path         string `json:"path"`
					}
					if json.Unmarshal([]byte(tc.Function.Arguments), &p) == nil {
						add(p.RelativePath)
						add(p.Path)
					}
				}
			}
		}
	}
	if len(out) > 40 {
		out = out[len(out)-40:]
	}
	return out
}
