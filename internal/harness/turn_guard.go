package harness

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

const (
	defaultFileInspectWarnLimit    = 8
	defaultFileInspectStuckLimit   = 12
	defaultReadOnlyNudgeStep       = 35
	defaultReadOnlyCapStep         = 65
	defaultShellGrepWarnLimit      = 12
	defaultShellGrepStuckLimit     = 22
	defaultVendorInspectWarnLimit  = 5
	defaultVendorInspectStuckLimit = 10
)

// stuckTrigger captures a loop condition that pauses or forces final synthesis.
type stuckTrigger struct {
	kind     string
	tool     string
	args     string
	sig      string
	repeat   int
	readOnly bool
}

// turnGuard owns all per-turn duplicate-skip and stuck-loop tracking state so
// mid-turn condensation and file mutations reset every counter through one Reset().
type turnGuard struct {
	seenCallCounts     map[string]int
	seenReadOutputs    map[string]string
	familyCounts       map[string]int
	familyWarned       map[string]bool
	fileInspectCounts  map[string]int
	fileInspectWarned  map[string]bool
	stepSigHistory     []string
	lastCallSig        string
	lastErrSig         string
	lastStepSig        string
	lastTrivialOutHash string
	callStreak         int
	errStreak          int
	stepStreak         int
	trivialOutStreak   int
	shellGrepCount     int
	shellGrepNudged    bool
	vendorInspectCount int
	vendorInspectNudge bool
	cycleWarned        bool
	readOnlySteps      int
	readNudged         bool
	lastSavedTokens    []int
	lastDurations      []time.Duration
}

func newTurnGuard() *turnGuard {
	return &turnGuard{
		seenCallCounts:    make(map[string]int),
		seenReadOutputs:   make(map[string]string),
		familyCounts:      make(map[string]int),
		familyWarned:      make(map[string]bool),
		fileInspectCounts: make(map[string]int),
		fileInspectWarned: make(map[string]bool),
	}
}

// Reset clears per-window loop counters and cached inspection outputs after a file edit
// or mid-turn condensation evicts prior context (preserving cumulative turn readOnlySteps).
func (g *turnGuard) Reset() {
	clear(g.seenCallCounts)
	clear(g.seenReadOutputs)
	clear(g.familyCounts)
	clear(g.familyWarned)
	clear(g.fileInspectCounts)
	clear(g.fileInspectWarned)
	g.stepSigHistory = nil
	g.lastCallSig = ""
	g.lastErrSig = ""
	g.lastStepSig = ""
	g.lastTrivialOutHash = ""
	g.callStreak = 0
	g.errStreak = 0
	g.stepStreak = 0
	g.trivialOutStreak = 0
	g.shellGrepCount = 0
	g.shellGrepNudged = false
	g.vendorInspectCount = 0
	g.vendorInspectNudge = false
	g.cycleWarned = false
}

// ExecuteWithDedup skips exact duplicate read/inspection tool calls when no file
// edits have occurred since the previous call, executing only fresh calls.
func (g *turnGuard) ExecuteWithDedup(ctx context.Context, r *Runner, calls []toolCall, out io.Writer) ([]toolOutcome, []bool) {
	outcomes := make([]toolOutcome, len(calls))
	skippedDup := make([]bool, len(calls))
	savedTokens := make([]int, len(calls))
	var toExec []toolCall
	var toExecIdx []int
	batchInspectKeys := make(map[string]int)

	for i, tc := range calls {
		if r.isDuplicateInspectableCall(tc) {
			key := canonicalCallKey(tc.Function.Name, tc.Function.Arguments)
			if prevOut, seen := g.seenReadOutputs[key]; seen {
				outcomes[i] = toolOutcome{text: prevOut}
				skippedDup[i] = true
				savedTokens[i] = max(0, (len(prevOut)+3)/4-40)
				continue
			}
			if stub, saved, hit := r.checkPersistedReadDedup(tc); hit {
				outcomes[i] = toolOutcome{text: stub}
				skippedDup[i] = true
				savedTokens[i] = saved
				continue
			}
			if firstIdx, inBatch := batchInspectKeys[key]; inBatch {
				skippedDup[i] = true
				outcomes[i] = toolOutcome{text: fmt.Sprintf("__DUP_BATCH_%d__", firstIdx)}
				continue
			}
			batchInspectKeys[key] = i
		}
		toExec = append(toExec, tc)
		toExecIdx = append(toExecIdx, i)
	}

	execStart := time.Now()
	if len(toExec) > 0 {
		execOutcomes := r.executeToolCallsStatusWithCtx(ctx, toExec, out)
		for j, idx := range toExecIdx {
			outcomes[idx] = execOutcomes[j]
		}
	}
	execDur := time.Since(execStart)
	perCallDur := execDur
	if len(toExec) > 1 {
		perCallDur = execDur / time.Duration(len(toExec))
	}

	for i, tc := range calls {
		if skippedDup[i] && strings.HasPrefix(outcomes[i].text, "__DUP_BATCH_") {
			key := canonicalCallKey(tc.Function.Name, tc.Function.Arguments)
			if firstIdx, ok := batchInspectKeys[key]; ok {
				outcomes[i] = outcomes[firstIdx]
				savedTokens[i] = max(0, (len(outcomes[i].text)+3)/4-40)
			}
		}
		if !skippedDup[i] && !outcomes[i].isErr && tc.Function.Name == "read_file" {
			r.recordPersistedRead(tc)
		}
	}
	g.lastSavedTokens = savedTokens
	durations := make([]time.Duration, len(calls))
	for i := range calls {
		if !skippedDup[i] {
			durations[i] = perCallDur
		}
	}
	g.lastDurations = durations
	return outcomes, skippedDup
}

// FlushToolTraces persists step_tool_traces linked with the persisted conversation_events seq
// when available (evSeqs may be nil when recording canceled steps before event persistence).
func (g *turnGuard) FlushToolTraces(r *Runner, calls []toolCall, outcomes []toolOutcome, skippedDup []bool, evSeqs []int) {
	if r == nil {
		return
	}
	for i, tc := range calls {
		if i >= len(outcomes) {
			break
		}
		evSeq := 0
		if i < len(evSeqs) {
			evSeq = evSeqs[i]
		}
		savedTok := 0
		if i < len(g.lastSavedTokens) {
			savedTok = g.lastSavedTokens[i]
		}
		var dur time.Duration
		if i < len(g.lastDurations) {
			dur = g.lastDurations[i]
		}
		dup := i < len(skippedDup) && skippedDup[i]
		ro := r.isInspectableReadOnlyCall(tc)
		r.recordToolTrace(tc, evSeq, outcomes[i].text, outcomes[i].isErr, dup, ro, savedTok, dur)
	}
}

// ObserveStep updates repeat/oscillation detectors, annotates tool responses with
// concise harness notices/warnings, and reports any stuck pause trigger.
func (g *turnGuard) ObserveStep(r *Runner, msg chatMessage, outcomes []toolOutcome, skippedDup []bool) ([]chatMessage, *stuckTrigger) {
	stepSigs := make([]string, len(msg.ToolCalls))
	stepToolMsgs := make([]chatMessage, len(msg.ToolCalls))
	var trig *stuckTrigger
	mutatedInStep := false
	silentStep := strings.TrimSpace(msg.Content) == ""

	for i, tc := range msg.ToolCalls {
		rawOut := outcomes[i].text
		outText := rawOut

		if !outcomes[i].isErr && tc.Function.Name == "run_command" && commandMutatesTetherMCP(tc.Function.Arguments) {
			r.markMCPResyncPending()
		}
		if !outcomes[i].isErr && (tc.Function.Name == "write_file" || tc.Function.Name == "edit_file") {
			g.Reset()
			g.readOnlySteps = 0
			g.readNudged = false
			mutatedInStep = true
			if p := inspectTargetPath(tc); p != "" {
				r.invalidatePersistedRead(p)
			}
		} else if !outcomes[i].isErr && tc.Function.Name == "run_command" && !isInspectionShellCommand(tc.Function.Arguments) {
			// Side-effecting shell commands may alter workspace files; invalidate cached read outputs.
			clear(g.seenReadOutputs)
		}
		if !skippedDup[i] && !outcomes[i].isErr && r.isDuplicateInspectableCall(tc) {
			g.seenReadOutputs[canonicalCallKey(tc.Function.Name, tc.Function.Arguments)] = rawOut
		}
		if tc.Function.Name == "run_command" && isShellGrepCommand(tc.Function.Arguments) {
			g.shellGrepCount++
		}
		vendorTarget := detectVendorInspectionTarget(tc)
		if vendorTarget != "" && !mutatedInStep {
			g.vendorInspectCount++
		}

		sig := toolCallSignature(tc.Function.Name, tc.Function.Arguments, rawOut)
		stepSigs[i] = sig
		g.seenCallCounts[sig]++
		if sig == g.lastCallSig {
			g.callStreak++
		} else {
			g.lastCallSig = sig
			g.callStreak = 1
		}
		if outcomes[i].isErr {
			esig := toolCallErrSignature(tc.Function.Name, tc.Function.Arguments)
			if esig == g.lastErrSig {
				g.errStreak++
			} else {
				g.lastErrSig = esig
				g.errStreak = 1
			}
		} else {
			g.lastErrSig = ""
			g.errStreak = 0
		}

		fam := commandFamilySignature(tc.Function.Name, tc.Function.Arguments)
		if fam != "" {
			g.familyCounts[fam]++
		}
		trimmedOut := strings.TrimSpace(rawOut)
		if silentStep && !mutatedInStep && len(trimmedOut) <= 32 {
			sum := sha256.Sum256([]byte(trimmedOut))
			h := fmt.Sprintf("%x", sum[:8])
			if h == g.lastTrivialOutHash {
				g.trivialOutStreak++
			} else {
				g.lastTrivialOutHash = h
				g.trivialOutStreak = 1
			}
		} else {
			g.lastTrivialOutHash = ""
			g.trivialOutStreak = 0
		}

		readOnly := r.isReadOnlyCall(tc)
		effectiveRO := r.isInspectableReadOnlyCall(tc)
		filePath := inspectTargetPath(tc)
		if filePath != "" {
			g.fileInspectCounts[filePath]++
		}
		outText = g.annotateToolOutput(outText, readOnly, skippedDup[i], sig, fam, filePath, vendorTarget)
		stepToolMsgs[i] = chatMessage{
			Role:       "tool",
			ToolCallID: tc.ID,
			Content:    outText,
		}
		if trig == nil {
			trig = g.checkCallStuck(tc, effectiveRO, sig, fam, filePath, vendorTarget, len(msg.ToolCalls))
		}
	}

	stepAllReadOnly := len(msg.ToolCalls) > 0 && !mutatedInStep
	if stepAllReadOnly {
		for _, tc := range msg.ToolCalls {
			if !r.isInspectableReadOnlyCall(tc) {
				stepAllReadOnly = false
				break
			}
		}
	}
	if stepAllReadOnly {
		g.readOnlySteps++
		if g.readOnlySteps >= defaultReadOnlyNudgeStep && !g.readNudged && len(stepToolMsgs) > 0 {
			g.readNudged = true
			stepToolMsgs[len(stepToolMsgs)-1].Content += "\n\n[TETHER HARNESS NOTICE: You have completed 35+ read-only exploration steps without editing files. Stop scanning additional files and synthesize your final answer from what you have already gathered.]"
		}
	}

	sortedStepSigs := append([]string(nil), stepSigs...)
	sort.Strings(sortedStepSigs)
	stepSig := strings.Join(sortedStepSigs, "|")
	if mutatedInStep {
		g.stepSigHistory = nil
		g.lastStepSig = ""
		g.stepStreak = 0
	} else if stepSig != "" {
		g.stepSigHistory = append(g.stepSigHistory, stepSig)
	}

	cyclePeriod, cycleCount := detectOscillationCycle(g.stepSigHistory)
	if trig == nil && cyclePeriod > 0 && cycleCount == 2 && !g.cycleWarned && len(stepToolMsgs) > 0 {
		g.cycleWarned = true
		stepToolMsgs[len(stepToolMsgs)-1].Content += fmt.Sprintf(
			"\n\n[TETHER HARNESS WARNING: Detected an oscillating %d-step tool cycle repeating without progress. Break out of this loop by changing strategy, inspecting the root error, or asking the user.]",
			cyclePeriod,
		)
	}
	if trig != nil {
		return stepToolMsgs, trig
	}

	if stepSig != "" && stepSig == g.lastStepSig {
		g.stepStreak++
	} else {
		g.lastStepSig = stepSig
		g.stepStreak = 1
	}
	toolLabel := ""
	if len(msg.ToolCalls) > 0 {
		toolLabel = msg.ToolCalls[0].Function.Name
	}
	if g.stepStreak >= defaultStuckRepeatLimit {
		return stepToolMsgs, &stuckTrigger{
			kind: "batch_repeat", tool: toolLabel, sig: stepSig, repeat: g.stepStreak, readOnly: stepAllReadOnly,
		}
	}
	if cyclePeriod > 0 && cycleCount >= 3 {
		cycleSig := strings.Join(g.stepSigHistory[len(g.stepSigHistory)-cyclePeriod:], "->")
		return stepToolMsgs, &stuckTrigger{
			kind: "cycle_repeat", tool: toolLabel, sig: cycleSig, repeat: cycleCount, readOnly: stepAllReadOnly,
		}
	}
	if stepAllReadOnly && g.readOnlySteps >= defaultReadOnlyCapStep {
		return stepToolMsgs, &stuckTrigger{
			kind: "read_budget", tool: toolLabel, repeat: g.readOnlySteps, readOnly: true,
		}
	}
	return stepToolMsgs, nil
}

func (g *turnGuard) annotateToolOutput(outText string, readOnly, skipped bool, sig, fam, filePath, vendorTarget string) string {
	switch {
	case skipped && readOnly:
		return "[TETHER HARNESS NOTICE: Exact duplicate call skipped (output already in context). Stop querying this target — use what you already observed or write your final answer now.]"
	case skipped:
		return "[TETHER HARNESS WARNING: Duplicate command skipped — this exact inspection command already returned the same result earlier in this turn without any file edits since. Do NOT repeat the same command or arguments again; synthesize what you already observed, change your approach, or ask the user for guidance.]"
	case readOnly && g.seenCallCounts[sig] == 2:
		outText += "\n\n[TETHER HARNESS NOTICE: You have already executed this exact read/search tool call earlier in this turn and received the same output. Stop re-reading the same file/pattern and synthesize your findings now.]"
	case !readOnly && (g.callStreak == 2 || g.errStreak == 2 || g.seenCallCounts[sig] == 2):
		outText += "\n\n[TETHER HARNESS WARNING: This exact tool call or error has already returned the same result twice in this turn. Do NOT repeat the same command or arguments again; synthesize what you already observed, change your approach, or ask the user for guidance.]"
	case filePath != "" && g.fileInspectCounts[filePath] == defaultFileInspectWarnLimit && !g.fileInspectWarned[filePath]:
		g.fileInspectWarned[filePath] = true
		outText += fmt.Sprintf("\n\n[TETHER HARNESS WARNING: You have inspected %s %d times in this turn without editing files. Read the full section once via read_file or synthesize your findings now.]", filePath, defaultFileInspectWarnLimit)
	case fam != "" && g.familyCounts[fam] == 6 && !g.familyWarned[fam]:
		g.familyWarned[fam] = true
		outText += "\n\n[TETHER HARNESS WARNING: You have run variations of the exact same piped base command 6 times without editing files. Stop micro-verifying line-by-line; use read_file once if needed or synthesize your answer now.]"
	case g.trivialOutStreak == 8:
		outText += "\n\n[TETHER HARNESS WARNING: 8 consecutive silent tool calls returned the exact same tiny output without any file edits. Stop spinning and synthesize your response or change strategy now.]"
	}
	if vendorTarget != "" && g.vendorInspectCount >= defaultVendorInspectWarnLimit && !g.vendorInspectNudge {
		g.vendorInspectNudge = true
		outText += fmt.Sprintf("\n\n[TETHER HARNESS WARNING: You have run %d inspection calls inside third-party dependencies (%s) without editing workspace files. Stop digging into dependency internals; edit your workspace files, check public types once, or ask the user if blocked.]", g.vendorInspectCount, vendorTarget)
	}
	if g.shellGrepCount >= defaultShellGrepWarnLimit && !g.shellGrepNudged {
		g.shellGrepNudged = true
		outText += "\n\n[TETHER HARNESS NOTICE: You have executed 12+ shell grep/find commands via run_command in this turn without editing files. Prefer native read_file/grep/glob (or enabled mcp_* tools when appropriate) and synthesize your findings instead of running more shell greps.]"
	}
	return outText
}

func (g *turnGuard) checkCallStuck(tc toolCall, readOnly bool, sig, fam, filePath, vendorTarget string, batchLen int) *stuckTrigger {
	switch {
	case g.callStreak >= defaultStuckRepeatLimit:
		return &stuckTrigger{
			kind: "tool_repeat", tool: tc.Function.Name, args: tc.Function.Arguments, sig: sig, repeat: g.callStreak, readOnly: readOnly,
		}
	case g.errStreak >= defaultStuckRepeatLimit:
		return &stuckTrigger{
			kind:     "error_repeat",
			tool:     tc.Function.Name,
			args:     tc.Function.Arguments,
			sig:      toolCallErrSignature(tc.Function.Name, tc.Function.Arguments),
			repeat:   g.errStreak,
			readOnly: readOnly,
		}
	case (batchLen > 1 && g.seenCallCounts[sig] >= defaultStuckRepeatLimit) || g.seenCallCounts[sig] >= 4:
		return &stuckTrigger{
			kind: "total_repeat", tool: tc.Function.Name, args: tc.Function.Arguments, sig: sig, repeat: g.seenCallCounts[sig], readOnly: readOnly,
		}
	case filePath != "" && g.fileInspectCounts[filePath] >= defaultFileInspectStuckLimit:
		return &stuckTrigger{
			kind: "file_spin", tool: tc.Function.Name, args: filePath, sig: "file:" + filePath, repeat: g.fileInspectCounts[filePath], readOnly: true,
		}
	case fam != "" && g.familyCounts[fam] >= 10:
		return &stuckTrigger{
			kind: "family_spin", tool: tc.Function.Name, args: strings.TrimPrefix(fam, "run_command:"), sig: fam, repeat: g.familyCounts[fam], readOnly: readOnly,
		}
	case vendorTarget != "" && g.vendorInspectCount >= defaultVendorInspectStuckLimit:
		return &stuckTrigger{
			kind: "vendor_spin", tool: tc.Function.Name, args: vendorTarget, sig: "vendor:" + vendorTarget, repeat: g.vendorInspectCount, readOnly: readOnly,
		}
	case g.shellGrepCount >= defaultShellGrepStuckLimit:
		return &stuckTrigger{
			kind: "shell_grep_spin", tool: tc.Function.Name, args: tc.Function.Arguments, sig: "shell_grep_spin", repeat: g.shellGrepCount, readOnly: readOnly,
		}
	case g.trivialOutStreak >= 12:
		return &stuckTrigger{
			kind: "output_stagnation", tool: tc.Function.Name, args: tc.Function.Arguments, sig: "trivial_out:" + g.lastTrivialOutHash, repeat: g.trivialOutStreak, readOnly: readOnly,
		}
	default:
		return nil
	}
}

func inspectTargetPath(tc toolCall) string {
	switch tc.Function.Name {
	case "read_file", "grep", "write_file", "edit_file", "file_outline", "code_lookup":
		var p struct {
			Path    string `json:"path"`
			RelPath string `json:"rel_path"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(tc.Function.Arguments)), &p) == nil {
			path := strings.TrimSpace(p.Path)
			if path == "" {
				path = strings.TrimSpace(p.RelPath)
			}
			if path != "" && path != "." {
				return path
			}
		}
	default:
		if strings.HasPrefix(tc.Function.Name, "mcp_") {
			var p struct {
				RelativePath string `json:"relative_path"`
				Path         string `json:"path"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(tc.Function.Arguments)), &p) == nil {
				path := strings.TrimSpace(p.RelativePath)
				if path == "" {
					path = strings.TrimSpace(p.Path)
				}
				if path != "" && path != "." {
					return path
				}
			}
		}
	}
	return ""
}
