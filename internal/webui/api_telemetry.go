package webui

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/repomap"
)

func (s *Server) handleTelemetrySummary(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	if threadID == "" && run != nil {
		threadID = run.ThreadID()
	}

	aggs, err := eng.AggregateTokenUsage(threadID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if aggs == nil {
		aggs = []core.UsageAggregate{}
	}

	waterfall, err := eng.ListTokenWaterfall(threadID, 40)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if waterfall == nil {
		waterfall = []core.TokenUsageRecord{}
	}

	var latestAnatomy core.ContextAnatomy
	for i := len(waterfall) - 1; i >= 0; i-- {
		if strings.TrimSpace(waterfall[i].AnatomyJSON) != "" && waterfall[i].AnatomyJSON != "{}" {
			if json.Unmarshal([]byte(waterfall[i].AnatomyJSON), &latestAnatomy) == nil {
				break
			}
		}
	}

	topTools, err := eng.TopToolStats(threadID, 12)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if topTools == nil {
		topTools = []core.ToolCostStat{}
	}

	// Strictly authorize hot file paths so ignored/secret files never leak to the UI.
	rawHotFiles, err := eng.TopHotFiles(threadID, 24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	mountEng := eng.Mount()
	hotFiles := make([]core.HotFileStat, 0, len(rawHotFiles))
	for _, f := range rawHotFiles {
		if mountEng.AuthorizePath(f.RelPath, mount.OpRead, "code").Allowed {
			hotFiles = append(hotFiles, f)
			if len(hotFiles) >= 12 {
				break
			}
		}
	}

	rtState, rtFound, _ := eng.LoadTurnRuntimeState(threadID, "")
	var rtPtr *core.TurnRuntimeState
	if rtFound {
		rtPtr = &rtState
	}

	dbStats, _ := eng.GetTelemetryDBStats()
	ctxWin := 128000
	if run != nil {
		ctxWin = run.ContextWindowTokens()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"thread_id":        threadID,
		"context_window":   ctxWin,
		"aggregates":       aggs,
		"waterfall":        waterfall,
		"latest_anatomy":   latestAnatomy,
		"top_tools":        topTools,
		"hot_files":        hotFiles,
		"runtime_state":    rtPtr,
		"db_stats":         dbStats,
		"saved_tokens_est": dbStats.TotalSavedTokensEst,
	})
}

func (s *Server) handleTelemetryTraces(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, run := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	q := r.URL.Query()
	threadID := strings.TrimSpace(q.Get("thread_id"))
	if threadID == "" && run != nil {
		threadID = run.ThreadID()
	}
	turnID := strings.TrimSpace(q.Get("turn_id"))
	limit := 100
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 300 {
		limit = 300
	}

	traces, err := eng.ListStepTraces(threadID, turnID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	mountEng := eng.Mount()
	for i := range traces {
		if tp := strings.TrimSpace(traces[i].RelPath); tp != "" {
			if !mountEng.AuthorizePath(tp, mount.OpRead, "code").Allowed {
				traces[i].RelPath = "[redacted]"
			}
		}
	}
	if traces == nil {
		traces = []core.StepToolTrace{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread_id": threadID,
		"turn_id":   turnID,
		"traces":    traces,
	})
}

func (s *Server) handleTelemetryPrune(slot *WorkspaceSlot, w http.ResponseWriter, r *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var req struct {
		MaxAgeDays        int `json:"max_age_days"`
		MaxRowsPerThread  int `json:"max_rows_per_thread"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.MaxAgeDays <= 0 {
		req.MaxAgeDays = core.DefaultTelemetryRetentionDays
	}
	if req.MaxRowsPerThread <= 0 {
		req.MaxRowsPerThread = core.DefaultTelemetryMaxRowsPerThread
	}

	deleted, err := eng.PruneTelemetry(req.MaxAgeDays, req.MaxRowsPerThread)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dbStats, _ := eng.GetTelemetryDBStats()
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":  deleted,
		"db_stats": dbStats,
	})
}

func (s *Server) handleCacheStatus(slot *WorkspaceSlot, w http.ResponseWriter, _ *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	stats, err := eng.CacheIndexStats()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if stats.TopRankedFiles == nil {
		stats.TopRankedFiles = []core.RankedFileSummary{}
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleCacheReindex(slot *WorkspaceSlot, w http.ResponseWriter, _ *http.Request) {
	eng, _ := slot.activeState()
	if eng == nil {
		writeError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	builder := repomap.NewBuilder(eng.Workspace, eng.CacheDB(), eng.Mount())
	rmStats, rmErr := builder.Refresh()
	kbIndexed, kbErr := eng.IndexDirectory(eng.Workspace, nil)
	kbPurged, _ := eng.ReconcileKB(nil)
	cacheStats, _ := eng.CacheIndexStats()
	if cacheStats.TopRankedFiles == nil {
		cacheStats.TopRankedFiles = []core.RankedFileSummary{}
	}
	if rmErr != nil {
		writeError(w, http.StatusInternalServerError, rmErr.Error())
		return
	}
	if kbErr != nil {
		writeError(w, http.StatusInternalServerError, kbErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repomap_stats": rmStats,
		"kb_indexed":    kbIndexed,
		"kb_purged":     kbPurged,
		"cache_stats":   cacheStats,
	})
}
