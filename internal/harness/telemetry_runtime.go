package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/mount"
)

func computeContextAnatomy(messages []chatMessage, tools []openAITool) core.ContextAnatomy {
	var a core.ContextAnatomy
	if len(tools) > 0 {
		if b, err := json.Marshal(tools); err == nil {
			a.Tools = (len(b) + 3) / 4
		}
	}
	for i, m := range messages {
		tok := EstimateMessagesTokens([]chatMessage{m})
		switch {
		case i == 0 && m.Role == "system":
			if idx := strings.Index(m.Content, "## Tier 3: Baseline RepoMap"); idx >= 0 {
				a.System += (idx + 3) / 4
				a.RepoMap += (len(m.Content) - idx + 3) / 4
			} else {
				a.System += tok
			}
		case isEpisodicSummaryMsg(m):
			a.Condense += tok
		case m.Role == "tool":
			a.ToolOutput += tok
		default:
			a.Chat += tok
		}
	}
	return a
}

func (r *Runner) recordCallUsageWithMeta(usageID string, snap callSnapshot, keyID string, reqMsgs []chatMessage, tools []openAITool, u apiUsage) {
	ctxWin := r.condenserConfig().ContextWindowTokens
	r.mu.Lock()
	if u.ttft > 0 {
		r.lastTTFT = u.ttft
	}
	if u.cacheHit > 0 || u.cacheMiss > 0 {
		r.lastCacheHitTokens = u.cacheHit
		r.lastCacheMissTokens = u.cacheMiss
	}
	tracker := r.usageTracker
	eng := r.engine
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	turnID := r.activeTurnID
	step := r.activeStep
	r.mu.Unlock()

	if tracker != nil {
		tracker.Record(usageID, u, ctxWin)
	}
	if eng == nil {
		return
	}

	prompt := u.promptTokens
	if prompt <= 0 && (u.cacheHit > 0 || u.cacheMiss > 0) {
		prompt = u.cacheHit + u.cacheMiss
	}
	miss := u.cacheMiss
	if miss == 0 && prompt >= u.cacheHit {
		miss = prompt - u.cacheHit
	}
	anatomy := computeContextAnatomy(reqMsgs, tools)
	anatomyBytes, _ := json.Marshal(anatomy)

	// /btw calls use isolated usage_id="btw" and never attach to Main turn_id or crew_id.
	recCrew := crewID
	recTurn := turnID
	recStep := step
	if usageID == "btw" {
		recCrew = ""
		recTurn = "btw"
		recStep = 0
	}
	_ = eng.RecordTokenUsage(core.TokenUsageRecord{
		ThreadID:         threadID,
		CrewID:           recCrew,
		TurnID:           recTurn,
		Step:             recStep,
		UsageID:          usageID,
		KeyID:            keyID,
		Provider:         snap.provider,
		Model:            snap.model,
		PromptTokens:     prompt,
		CachedTokens:     u.cacheHit,
		MissTokens:       miss,
		CompletionTokens: u.completionTokens,
		TTFTMs:           u.ttft.Milliseconds(),
		ContextWindow:    ctxWin,
		AnatomyJSON:      string(anatomyBytes),
	})
}

func (r *Runner) hydrateTelemetryStateLocked(threadID string) {
	if r == nil || r.engine == nil || strings.TrimSpace(threadID) == "" {
		return
	}
	eng := r.engine
	crewID := r.crewID
	if aggs, err := eng.AggregateTokenUsage(threadID); err == nil && len(aggs) > 0 && r.usageTracker != nil {
		r.usageTracker.SeedFromAggregates(aggs)
	}
	if st, ok, err := eng.LoadTurnRuntimeState(threadID, crewID); err == nil && ok {
		r.condenseEpoch = st.CondenseEpoch
		if st.LastPromptMode != "" {
			r.lastPromptMode = st.LastPromptMode
		}
		if st.LastTodoDigest != "" {
			r.lastTodoDigest = st.LastTodoDigest
		}
		if len(st.PendingNotices) > 0 && len(r.pendingTailNotices) == 0 {
			r.pendingTailNotices = append([]string(nil), st.PendingNotices...)
		}
		if st.StuckStreakSig != "" {
			r.lastStuckSig = st.StuckStreakSig
			r.stuckStreakCount = st.StuckStreakCount
		}
	}
}

func (r *Runner) persistRuntimeState(readOnlySteps int) {
	if r == nil {
		return
	}
	r.mu.RLock()
	eng := r.engine
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	st := core.TurnRuntimeState{
		ThreadID:         threadID,
		CrewID:           crewID,
		CondenseEpoch:    r.condenseEpoch,
		LastPromptMode:   r.lastPromptMode,
		LastTodoDigest:   r.lastTodoDigest,
		PendingNotices:   append([]string(nil), r.pendingTailNotices...),
		StuckStreakSig:   r.lastStuckSig,
		StuckStreakCount: r.stuckStreakCount,
		ReadOnlySteps:    readOnlySteps,
	}
	r.mu.RUnlock()

	if eng == nil || threadID == "" {
		return
	}
	r.warmCacheMu.Lock()
	st.WarmCachePings = r.warmCachePings
	r.warmCacheMu.Unlock()
	_ = eng.SaveTurnRuntimeState(st)
}

func (r *Runner) currentCondenseEpoch() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.condenseEpoch
}

func extractReadFileParams(rawArgs string) (relPath string, startLine int, endLine int) {
	var p struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(rawArgs)), &p) == nil {
		return strings.TrimSpace(p.Path), p.StartLine, p.EndLine
	}
	return "", 0, 0
}

func (r *Runner) hashAuthorizedWorkspaceFile(rawPath string) (relPath string, shaHex string, sizeBytes int64, ok bool) {
	if r == nil || r.engine == nil || strings.TrimSpace(rawPath) == "" {
		return "", "", 0, false
	}
	dec := r.engine.Mount().AuthorizePath(rawPath, mount.OpRead, r.ModeName())
	if !dec.Allowed || dec.IsDir {
		return "", "", 0, false
	}
	info, err := os.Stat(dec.CanonicalPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return "", "", 0, false
	}
	data, err := os.ReadFile(dec.CanonicalPath)
	if err != nil {
		return "", "", 0, false
	}
	sum := sha256.Sum256(data)
	return dec.RelPath, hex.EncodeToString(sum[:16]), info.Size(), true
}

// checkPersistedReadDedup checks telemetry.db for an identical, un-invalidated read_file
// range whose content SHA-256 still matches disk AND was already loaded in the current
// condensation epoch (ensuring the file content is still present in active context).
func (r *Runner) checkPersistedReadDedup(tc toolCall) (stub string, savedTokens int, hit bool) {
	if r == nil || r.engine == nil || tc.Function.Name != "read_file" {
		return "", 0, false
	}
	rawPath, startLine, endLine := extractReadFileParams(tc.Function.Arguments)
	if rawPath == "" {
		return "", 0, false
	}
	relPath, diskHash, sizeBytes, ok := r.hashAuthorizedWorkspaceFile(rawPath)
	if !ok {
		return "", 0, false
	}

	r.mu.RLock()
	threadID := r.effectiveThreadIDLocked()
	curEpoch := r.condenseEpoch
	r.mu.RUnlock()
	if threadID == "" {
		return "", 0, false
	}

	// Match exact range first, or a full-file read (0, 0) covering this range in the same epoch.
	rec, found, err := r.engine.GetInspectedFile(threadID, relPath, startLine, endLine)
	if err != nil || !found || rec.Invalidated || rec.ContentSHA256 != diskHash || rec.LastCondenseEpoch != curEpoch {
		if startLine > 0 || endLine > 0 {
			fullRec, fullFound, ferr := r.engine.GetInspectedFile(threadID, relPath, 0, 0)
			if ferr != nil || !fullFound || fullRec.Invalidated || fullRec.ContentSHA256 != diskHash || fullRec.LastCondenseEpoch != curEpoch || sizeBytes > 16*1024 {
				return "", 0, false
			}
			rec = fullRec
		} else {
			return "", 0, false
		}
	}

	estFullTok := int((sizeBytes + 3) / 4)
	if estFullTok > 8000 {
		estFullTok = 8000
	}
	stubText := fmt.Sprintf(
		"[TETHER HARNESS NOTICE: %s is unchanged (sha256=%s, already inspected %d× in current context at step #%d). Do NOT re-read unchanged files — use lines already in context or specify a narrow un-read start_line/end_line.]",
		relPath, diskHash[:10], rec.InspectCount, rec.LastStep,
	)
	saved := estFullTok - (len(stubText)+3)/4
	if saved < 0 {
		saved = 0
	}
	return stubText, saved, true
}

func (r *Runner) recordPersistedRead(tc toolCall) {
	if r == nil || r.engine == nil || tc.Function.Name != "read_file" {
		return
	}
	rawPath, startLine, endLine := extractReadFileParams(tc.Function.Arguments)
	if rawPath == "" {
		return
	}
	relPath, diskHash, _, ok := r.hashAuthorizedWorkspaceFile(rawPath)
	if !ok {
		return
	}
	r.mu.RLock()
	threadID := r.effectiveThreadIDLocked()
	turnID := r.activeTurnID
	step := r.activeStep
	epoch := r.condenseEpoch
	r.mu.RUnlock()
	if threadID == "" {
		return
	}
	_ = r.engine.UpsertInspectedFile(core.InspectedFileRecord{
		ThreadID:          threadID,
		RelPath:           relPath,
		StartLine:         startLine,
		EndLine:           endLine,
		ContentSHA256:     diskHash,
		LastTurnID:        turnID,
		LastStep:          step,
		LastCondenseEpoch: epoch,
	})
}

func (r *Runner) invalidatePersistedRead(rawPath string) {
	if r == nil || r.engine == nil || strings.TrimSpace(rawPath) == "" {
		return
	}
	rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawPath)))
	if dec := r.engine.Mount().AuthorizePath(rawPath, mount.OpRead, r.ModeName()); dec.RelPath != "" {
		rel = dec.RelPath
	}
	r.mu.RLock()
	threadID := r.effectiveThreadIDLocked()
	r.mu.RUnlock()
	_ = r.engine.InvalidateInspectedFile(threadID, rel)
}

func (r *Runner) recordToolTrace(tc toolCall, eventSeq int, outText string, isErr, wasDedup, isReadOnly bool, savedTok int, dur time.Duration) {
	if r == nil || r.engine == nil {
		return
	}
	r.mu.RLock()
	threadID := r.effectiveThreadIDLocked()
	crewID := r.crewID
	turnID := r.activeTurnID
	step := r.activeStep
	r.mu.RUnlock()
	if threadID == "" {
		return
	}
	relPath := inspectTargetPath(tc)
	startLine, endLine := 0, 0
	if tc.Function.Name == "read_file" {
		_, startLine, endLine = extractReadFileParams(tc.Function.Arguments)
	}
	sum := sha256.Sum256([]byte(canonicalCallKey(tc.Function.Name, tc.Function.Arguments)))
	_ = r.engine.RecordStepToolTrace(core.StepToolTrace{
		ThreadID:        threadID,
		CrewID:          crewID,
		TurnID:          turnID,
		Step:            step,
		EventSeq:        eventSeq,
		ToolName:        tc.Function.Name,
		RelPath:         relPath,
		StartLine:       startLine,
		EndLine:         endLine,
		ArgsHash:        hex.EncodeToString(sum[:8]),
		OutputBytes:     len(outText),
		OutputTokensEst: (len(outText) + 3) / 4,
		SavedTokensEst:  savedTok,
		WasDedupSkip:    wasDedup,
		IsError:         isErr,
		IsReadOnly:      isReadOnly,
		DurationMs:      dur.Milliseconds(),
	})
}

// TelemetryBadge formats a compact single-line telemetry indicator for the TUI footer.
func (r *Runner) TelemetryBadge() string {
	if r == nil {
		return ""
	}
	m := r.UsageMetrics("main")
	if m.Calls == 0 {
		return ""
	}
	ctxWin := r.ContextWindowTokens()
	if ctxWin <= 0 {
		ctxWin = 128000
	}
	hitPct := int(m.CacheHitRatio*100 + 0.5)
	badge := fmt.Sprintf("ctx %s/%s · %d%% hit", formatCompactCount(int64(m.LastTurnTokens)), formatCompactCount(int64(ctxWin)), hitPct)
	if r.engine != nil {
		if stats, err := r.engine.GetTelemetryDBStats(); err == nil && stats.TotalSavedTokensEst > 0 {
			badge += fmt.Sprintf(" · saved %s", formatCompactCount(stats.TotalSavedTokensEst))
		}
	}
	return badge
}

// UsageObservatorySummary renders a detailed, structured Process Observatory report for CLI/TUI `/usage`.
func (r *Runner) UsageObservatorySummary() string {
	if r == nil {
		return "Telemetry unavailable."
	}
	var b strings.Builder
	b.WriteString(r.TokensSummary())

	if r.engine == nil {
		return b.String()
	}
	threadID := r.ThreadID()
	if wf, err := r.engine.ListTokenWaterfall(threadID, 20); err == nil && len(wf) > 0 {
		for i := len(wf) - 1; i >= 0; i-- {
			var a core.ContextAnatomy
			if wf[i].AnatomyJSON != "" && wf[i].AnatomyJSON != "{}" && json.Unmarshal([]byte(wf[i].AnatomyJSON), &a) == nil {
				total := a.System + a.RepoMap + a.Tools + a.Chat + a.ToolOutput + a.Condense
				if total > 0 {
					fmt.Fprintf(&b, "\nContext Anatomy (last call ~%s tok): sys=%s repomap=%s tools=%s chat=%s tool_out=%s condense=%s",
						formatCompactCount(int64(total)),
						formatCompactCount(int64(a.System)), formatCompactCount(int64(a.RepoMap)),
						formatCompactCount(int64(a.Tools)), formatCompactCount(int64(a.Chat)),
						formatCompactCount(int64(a.ToolOutput)), formatCompactCount(int64(a.Condense)),
					)
				}
				break
			}
		}
	}

	if dbStats, err := r.engine.GetTelemetryDBStats(); err == nil {
		if dbStats.TotalSavedTokensEst > 0 {
			fmt.Fprintf(&b, "\nRead-Dedup Savings: ~%s tokens avoided (%d traces recorded)",
				formatCompactCount(dbStats.TotalSavedTokensEst), dbStats.StepTraceRows)
		}
	}

	if tools, err := r.engine.TopToolStats(threadID, 5); err == nil && len(tools) > 0 {
		b.WriteString("\nTop Tools (by output tokens):")
		for _, t := range tools {
			fmt.Fprintf(&b, "\n  - %-14s calls=%d out~%s tok dedup=%d saved~%s err=%d",
				t.ToolName, t.Calls, formatCompactCount(t.OutputTokensEst), t.DedupSkips, formatCompactCount(t.SavedTokensEst), t.ErrorCount)
		}
	}

	if files, err := r.engine.TopHotFiles(threadID, 8); err == nil && len(files) > 0 {
		mountEng := r.engine.Mount()
		shown := 0
		for _, f := range files {
			if !mountEng.AuthorizePath(f.RelPath, mount.OpRead, "code").Allowed {
				continue
			}
			if shown == 0 {
				b.WriteString("\nHot Inspected Files:")
			}
			fmt.Fprintf(&b, "\n  - %s (%dx, dedup=%d, out~%s tok)", f.RelPath, f.InspectCalls, f.DedupSkips, formatCompactCount(f.OutputTokensEst))
			shown++
			if shown >= 5 {
				break
			}
		}
	}
	return b.String()
}

// InspectDBSummary renders a compact audit of session.db, telemetry.db, and cache.db v2 for `/inspect db`.
func (r *Runner) InspectDBSummary() string {
	if r == nil || r.engine == nil {
		return "Database engine unavailable."
	}
	dbStats, _ := r.engine.GetTelemetryDBStats()
	cacheStats, _ := r.engine.CacheIndexStats()

	var b strings.Builder
	fmt.Fprintf(&b, "Tether SQLite Observatory (%s)\n", r.engine.Workspace)
	fmt.Fprintf(&b, "  session.db   : %s (WAL %s) · events=%d (visible=%d) · decisions=%d · patterns=%d\n",
		formatBytesShort(dbStats.SessionDBBytes), formatBytesShort(dbStats.SessionWALBytes),
		dbStats.ConversationEvents, dbStats.VisibleEvents, dbStats.DecisionsCount, dbStats.PatternsCount)
	fmt.Fprintf(&b, "  telemetry.db : %s (WAL %s) · mode=%s · usage=%d · traces=%d · inspected=%d · saved~%s tok\n",
		formatBytesShort(dbStats.TelemetryDBBytes), formatBytesShort(dbStats.TelemetryWALBytes),
		dbStats.TelemetryMode, dbStats.UsageLedgerRows, dbStats.StepTraceRows, dbStats.InspectedFileRows,
		formatCompactCount(dbStats.TotalSavedTokensEst))
	fmt.Fprintf(&b, "  cache.db v%d  : %s (WAL %s) · ws_files=%d · repo_files=%d · symbols=%d · refs=%d · kb=%d files (%d chunks)",
		cacheStats.SchemaVersion, formatBytesShort(cacheStats.CacheDBBytes), formatBytesShort(cacheStats.CacheWALBytes),
		cacheStats.WorkspaceFiles, cacheStats.RepoFiles, cacheStats.RepoSymbols, cacheStats.RepoRefs,
		cacheStats.KBFiles, cacheStats.KBChunks)
	if len(cacheStats.TopRankedFiles) > 0 {
		b.WriteString("\nTop Ranked RepoMap Files (production-first):")
		limit := min(5, len(cacheStats.TopRankedFiles))
		for i := 0; i < limit; i++ {
			rf := cacheStats.TopRankedFiles[i]
			fmt.Fprintf(&b, "\n  %d. %s [%s] syms=%d refs=%d score=%.0f",
				i+1, rf.RelPath, rf.Lang, rf.SymbolCount, rf.InDegree, rf.RankScore)
		}
	}
	return b.String()
}

func formatCompactCount(n int64) string {
	if n >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(n)/1000000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func formatBytesShort(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
