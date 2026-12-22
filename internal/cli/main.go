package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/crossparties/tether/internal/adapter"
	"github.com/crossparties/tether/internal/core"
	"github.com/crossparties/tether/internal/doctor"
	"github.com/crossparties/tether/internal/harness"
	"github.com/crossparties/tether/internal/hooks"
	"github.com/crossparties/tether/internal/mcp"
	"github.com/crossparties/tether/internal/mount"
	"github.com/crossparties/tether/internal/safety"
	"github.com/crossparties/tether/internal/snapshot"
	"github.com/crossparties/tether/internal/tui"
	"github.com/crossparties/tether/internal/tui/views"
	"github.com/crossparties/tether/internal/ui"
)

const version = core.AppVersion

func Main() {
	if len(os.Args) < 2 {
		cmdRun(nil)
		return
	}

	switch os.Args[1] {
	case "setup":
		cmdSetup(os.Args[2:])
	case "init":
		cmdInit()
	case "web":
		cmdWeb(os.Args[2:])
	case "mcp":
		cmdMCP(os.Args[2:])
	case "hook":
		cmdHook()
	case "mode":
		cmdMode()
	case "undo":
		cmdUndo(os.Args[2:])
	case "status":
		cmdStatus()
	case "doctor":
		cmdDoctor()
	case "install":
		cmdInstall()
	case "tui":
		cmdRun(append([]string{"--tui"}, os.Args[2:]...))
	case "run", "agent", "chat":
		cmdRun(os.Args[2:])
	case "version", "--version", "-v", "-version":
		fmt.Printf("tether v%s\n", ui.Bold(version))
	case "help", "--help", "-h":
		printUsage()
	default:
		// Allow flags or direct prompt right after `tether` (Aider / Claude Code style)
		cmdRun(os.Args[1:])
	}
}

// cmdInit initializes tether in the current project
func cmdInit() {
	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	engine, err := core.NewEngine(workspace)
	if err != nil {
		fatalf("initializing: %v", err)
		os.Exit(1)
	}
	defer engine.Close()

	_ = engine.EnsureGitignore()
	createdIgnore, ignorePath, ignoreErr := mount.InitIgnoreFile(workspace, engine.WriteDB())

	fmt.Printf("%s in %s\n", ui.Success("✓ Initialized tether"), ui.Path(workspace))
	fmt.Printf("  %s .tether/session.db and .tether/cache.db ready\n", ui.Dim("→"))
	fmt.Printf("  %s .gitignore updated\n", ui.Dim("→"))
	if ignoreErr != nil {
		fmt.Printf("  %s .tether/ignore warning: %v\n", ui.Warn("▲"), ignoreErr)
	} else if createdIgnore {
		fmt.Printf("  %s seeded %s\n", ui.Dim("→"), ui.Path(filepath.Base(filepath.Dir(ignorePath))+"/"+filepath.Base(ignorePath)))
	} else {
		fmt.Printf("  %s using existing .tether/ignore\n", ui.Dim("→"))
	}

	// Detect and store multi-stack project settings in deterministic order.
	settings := core.DetectProjectSettings(workspace)
	var keys []string
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := settings[k]
		_ = engine.SetProjectSetting(k, v)
		fmt.Printf("  %s detected %s: %s\n", ui.Dim("→"), ui.Bold(k), v)
	}

	if creds, cerr := harness.LoadAllCredentials(); cerr == nil && len(creds) == 0 {
		fmt.Printf("  %s No global API keys found yet. Run %s or %s.\n",
			ui.Dim("→"), ui.Bold("tether setup"), ui.Bold("tether web"))
	}
}

// cmdHook handles lifecycle hook events from agents
func cmdHook() {
	if len(os.Args) < 3 {
		fmt.Fprintf(os.Stderr, "usage: tether hook <PreInvocation|PreToolUse|PostToolUse>\n")
		os.Exit(1)
	}

	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	engine, err := core.NewEngine(workspace)
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}
	defer engine.Close()

	handler := hooks.NewHandler(engine)
	hookType := os.Args[2]

	result, err := handler.Handle(hookType, os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hook error: %v\n", err)
		os.Exit(1)
	}

	fmt.Print(result)

	// Hard OS Exit Code 2 enforcement for tool denial
	if strings.Contains(result, `"decision":"deny"`) {
		if strings.Contains(result, "PLAN mode") || strings.Contains(result, "[PLAN MODE]") {
			fmt.Fprintf(os.Stderr, "\n┌────────────────────────────── TETHER GUARD ──────────────────────────────┐\n")
			fmt.Fprintf(os.Stderr, "│ 🛑 ACTION BLOCKED: Repository is locked in [PLAN MODE]                   │\n")
			fmt.Fprintf(os.Stderr, "├──────────────────────────────────────────────────────────────────────────┤\n")
			fmt.Fprintf(os.Stderr, "│ Guardrail prevents code mutation before architectural plan approval.     │\n")
			fmt.Fprintf(os.Stderr, "├──────────────────────────────────────────────────────────────────────────┤\n")
			fmt.Fprintf(os.Stderr, "│ 💡 ALLOWED ACTIONS:                                                      │\n")
			fmt.Fprintf(os.Stderr, "│   1. Write plans/specifications in `.tether/PLAN.md`, `docs/`, `.agents/` │\n")
			fmt.Fprintf(os.Stderr, "│   2. Present implementation inline in chat response                      │\n")
			fmt.Fprintf(os.Stderr, "│                                                                          │\n")
			fmt.Fprintf(os.Stderr, "│ 🔓 TO UNLOCK CODE MUTATION:                                              │\n")
			fmt.Fprintf(os.Stderr, "│   • Developer CLI: $ tether mode code                                    │\n")
			fmt.Fprintf(os.Stderr, "│   • Agent MCP:     Call MCP tool `mode_set(mode=\"code\")`                 │\n")
			fmt.Fprintf(os.Stderr, "└──────────────────────────────────────────────────────────────────────────┘\n\n")
		} else {
			fmt.Fprintf(os.Stderr, "\n┌────────────────────────────── TETHER GUARD ──────────────────────────────┐\n")
			fmt.Fprintf(os.Stderr, "│ 🛑 SECURITY BOUNDARY BLOCKED: Protected path, secret, or shell operation │\n")
			fmt.Fprintf(os.Stderr, "├──────────────────────────────────────────────────────────────────────────┤\n")
			fmt.Fprintf(os.Stderr, "│ Direct access to secrets, .tether/ DBs, or unsafe shell forms is denied.│\n")
			fmt.Fprintf(os.Stderr, "│ Use Tether core tools (kb_search, todo_manage, decision_add) instead.    │\n")
			fmt.Fprintf(os.Stderr, "└──────────────────────────────────────────────────────────────────────────┘\n\n")
		}
		os.Exit(2)
	}
}

// cmdMode inspects or toggles the execution mode (code | plan | review)
func cmdMode() {
	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	engine, err := core.NewEngine(workspace)
	if err != nil {
		fatalf("initializing: %v", err)
		os.Exit(1)
	}
	defer engine.Close()

	if len(os.Args) < 3 {
		mode := engine.GetMode()
		fmt.Printf("Current Tether mode: [%s]\n", ui.Bold(strings.ToUpper(mode)))
		if mode == "plan" {
			fmt.Printf("  %s Codebase writes: %s\n", ui.Dim("•"), ui.Error("BLOCKED"))
			fmt.Printf("  %s Plan writes:    %s\n", ui.Dim("•"), ui.Success("ALLOWED in docs/** and .agents/**"))
			fmt.Printf("  %s To unlock:      Run 'tether mode code'\n", ui.Dim("•"))
		} else if mode == "review" {
			fmt.Printf("  %s Codebase writes: %s\n", ui.Dim("•"), ui.Error("BLOCKED (read-only review mode)"))
			fmt.Printf("  %s To unlock:      Run 'tether mode code'\n", ui.Dim("•"))
		} else {
			fmt.Printf("  %s Codebase writes: %s\n", ui.Dim("•"), ui.Success("UNRESTRICTED"))
			fmt.Printf("  %s To plan:        Run 'tether mode plan'\n", ui.Dim("•"))
		}
		return
	}

	targetMode := strings.ToLower(os.Args[2])
	if targetMode != "code" && targetMode != "plan" && targetMode != "review" {
		fatalf("invalid mode '%s'. Valid modes: 'code', 'plan', 'review'", targetMode)
		os.Exit(1)
	}

	if err := engine.SetMode(targetMode); err != nil {
		fatalf("setting mode: %v", err)
		os.Exit(1)
	}

	if targetMode == "plan" {
		fmt.Println(ui.Warn("🔒 Switched to [PLAN MODE]"))
		fmt.Printf("  %s Codebase mutations are now %s.\n", ui.Dim("•"), ui.Error("BLOCKED"))
		fmt.Printf("  %s Plan artifacts in docs/ are permitted.\n", ui.Dim("•"))
	} else if targetMode == "code" {
		fmt.Println(ui.Success("🔓 Switched to [CODE MODE]"))
		fmt.Printf("  %s Codebase mutations are now %s.\n", ui.Dim("•"), ui.Success("UNLOCKED"))
	} else {
		fmt.Println(ui.Accent("👁️ Switched to [REVIEW MODE]"))
		fmt.Printf("  %s Read-only inspection mode active.\n", ui.Dim("•"))
	}
}

// cmdUndo restores files captured by the snapshot store for a given turn, or
// for the most recent turn when no --turn flag is supplied.
func cmdUndo(args []string) {
	turn := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--turn", "-t":
			if i+1 >= len(args) {
				fatalf("--turn requires a value")
				os.Exit(1)
			}
			i++
			turn = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				fatalf("unknown flag %q", args[i])
				os.Exit(1)
			}
			// A bare argument is treated as the turn id.
			turn = args[i]
		}
	}

	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	store := snapshot.New(workspace)

	if turn == "" {
		last, err := store.LastTurn()
		if err != nil {
			fatalf("could not read snapshots: %v", err)
			os.Exit(1)
		}
		if last == "" {
			fmt.Println(ui.Dim("ℹ Nothing to undo — no snapshot recorded yet."))
			fmt.Println(ui.Dim("  Snapshots are taken before each file write, so run the agent first."))
			return
		}
		turn = last
	}

	restored, err := store.Restore(turn, workspace)
	for _, path := range restored {
		fmt.Printf("↩ restored %s\n", ui.Path(path))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s for turn %s: %v\n", ui.Warn("⚠ Undo partially failed"), ui.Bold(turn), err)
		if len(restored) == 0 {
			os.Exit(1)
		}
		fmt.Println(ui.Dim("  Files listed above were restored; the rest were left untouched."))
		return
	}
	if len(restored) == 0 {
		fmt.Printf("ℹ Turn %s had no captured files.\n", ui.Bold(turn))
		return
	}
	fmt.Printf("%s — %d file(s) restored from turn %s.\n",
		ui.Success("✓ Undo complete"), len(restored), ui.Bold(turn))
}

// cmdStatus prints the substrate observability dashboard
func cmdStatus() {
	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	engine, err := core.NewEngine(workspace)
	if err != nil {
		fatalf("initializing: %v", err)
		os.Exit(1)
	}
	defer engine.Close()

	mode := engine.GetMode()
	modeBadge := ui.Success("🟢 [ CODE MODE ]") + "  (mutation allowed)"
	writeBoundary := "UNRESTRICTED (full file write access)"
	if mode == "plan" {
		modeBadge = ui.Warn("🟡 [ PLAN MODE ]") + "  (mutation restricted)"
		writeBoundary = "RESTRICTED (writes allowed ONLY in docs/** and .agents/**)"
	} else if mode == "review" {
		modeBadge = ui.Warn("🔵 [ REVIEW MODE ]") + "  (read-only)"
		writeBoundary = "READ-ONLY (all codebase writes blocked)"
	}

	decisions, _ := engine.GetDecisions()
	patterns, _ := engine.GetPatterns()
	kbStats, _ := engine.KBStatus()
	todos, _ := engine.ListTodos(true)

	pendingCount := 0
	completedCount := 0
	for _, t := range todos {
		if t.Status == "completed" {
			completedCount++
		} else {
			pendingCount++
		}
	}

	fmt.Println()
	fmt.Println("  " + ui.Bold("╺┳╸┏━╸╺┳╸┓ ┏┓┏━╸┏━┓") + "   " + ui.Title("TETHER v"+version))
	fmt.Println("   " + ui.Dim("┃ ┣╸  ┃ ┣━┫┣╸ ┣┳┛") + "   " + ui.Dim("Deterministic Cognitive Substrate"))
	fmt.Println("   " + ui.Dim("╹ ┗━╸ ╹ ╹ ┗┗━╸╹┗━") + "   " + ui.Dim("Local-First AI Agent Gatekeeper"))
	fmt.Println()
	fmt.Println(ui.Dim("┌─ ") + ui.Title("WORKSPACE & IDENTITY") + ui.Dim(" ──────────────────────────────────────────────────┐"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-14s", "Directory:")), ui.Pad(ui.Path(truncateStr(engine.Workspace, 58)), 58), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-14s", "Git Branch:")), ui.Pad(ui.Bold(truncateStr(engine.Branch, 58)), 58), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-14s", "Session ID:")), ui.Pad(ui.Dim(truncateStr(engine.SessionID, 58)), 58), ui.Dim("│"))
	fmt.Println(ui.Dim("└─────────────────────────────────────────────────────────────────────────┘"))
	fmt.Println(ui.Dim("┌─ ") + ui.Title("GOVERNANCE ENGINE") + ui.Dim(" ─────────────────────────────────────────────────────┐"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "Substrate Mode:")), ui.Pad(modeBadge, 54), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "Write Boundary:")), ui.Pad(truncateStr(writeBoundary, 54), 54), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "MCP Protocol:")), ui.Pad(ui.Success("READY")+" (stdio ndjson JSON-RPC 2.0)", 54), ui.Dim("│"))
	fmt.Println(ui.Dim("└─────────────────────────────────────────────────────────────────────────┘"))
	fmt.Println(ui.Dim("┌─ ") + ui.Title("SUBSTRATE MEMORY") + ui.Dim(" ──────────────────────────────────────────────────────┐"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "Decisions:")), ui.Pad(fmt.Sprintf("%d recorded", len(decisions)), 54), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "Learned Patterns:")), ui.Pad(fmt.Sprintf("%d active", len(patterns)), 54), ui.Dim("│"))
	fmt.Printf("%s%s%s%s\n", ui.Dim("│ "), ui.Dim(fmt.Sprintf("%-18s", "Knowledge Base:")), ui.Pad(fmt.Sprintf("%d files (%d FTS5 chunks)", kbStats.TotalFiles, kbStats.TotalChunks), 54), ui.Dim("│"))
	fmt.Println(ui.Dim("└─────────────────────────────────────────────────────────────────────────┘"))
	fmt.Println(ui.Dim("┌─ ") + ui.Title(fmt.Sprintf("TASKS & TODOS [%d pending, %d completed]", pendingCount, completedCount)) + ui.Dim(" ───────────────────────────────┐"))
	if len(todos) == 0 {
		fmt.Println(ui.Dim("│ ") + ui.Pad(ui.Dim("No tasks recorded for this session."), 71) + ui.Dim("│"))
	} else {
		limit := 5
		if len(todos) < limit {
			limit = len(todos)
		}
		for i := 0; i < limit; i++ {
			t := todos[i]
			icon := ui.Dim("◻")
			if t.Status == "completed" {
				icon = ui.Success("✔")
			}
			line := ui.Pad(fmt.Sprintf("%s #%d %s", icon, t.ID, truncateStr(t.Description, 60)), 71)
			fmt.Println(ui.Dim("│ ") + line + ui.Dim("│"))
		}
		if len(todos) > limit {
			fmt.Printf("%s %s\n", ui.Dim("│ "+fmt.Sprintf("  ... and %d more tasks", len(todos)-limit)), ui.Dim("                                                  │"))
		}
	}
	fmt.Println(ui.Dim("└─────────────────────────────────────────────────────────────────────────┘"))
	fmt.Println()

	if mode == "plan" {
		fmt.Println(ui.Accent("💡 Quick Action:") + "  " + ui.Dim("Run 'tether mode code' to unlock codebase mutation."))
	} else {
		fmt.Println(ui.Accent("💡 Quick Action:") + "  " + ui.Dim("Run 'tether mode plan' to lock codebase in planning mode."))
	}
	fmt.Println()
}

// cmdDoctor verifies environment and substrate integrity (100% read-only unless --fix is passed)
func cmdDoctor() {
	fix := false
	for _, arg := range os.Args[2:] {
		switch arg {
		case "--fix":
			fix = true
		default:
			fatalf("unknown doctor flag %q (supported: --fix)", arg)
		}
	}

	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	runDoctor(workspace, fix, os.Stdout)
}

func runDoctor(workspace string, fix bool, out io.Writer) (passed, warnings, failed int) {
	rep := doctor.Run(workspace, fix, version)
	rep.Render(out)
	return rep.Passed, rep.Warnings, rep.Failed
}

// fatalf prints a styled error to stderr and exits. Every command funnels its
// failures through here so error output reads the same everywhere, and so the
// "error: " prefix is written once instead of at 25 call sites.
func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", ui.Error("error:"), fmt.Sprintf(format, args...))
	os.Exit(1)
}

// truncateStr truncates a string to maxLen runes or pads with spaces if shorter
func truncateStr(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) > maxLen {
		return string(runes[:maxLen-3]) + "..."
	}
	return s
}

// cmdInstall wires tether into the specified agent
func cmdInstall() {
	agent := "agy" // default
	if len(os.Args) >= 3 {
		agent = os.Args[2]
	}

	if err := adapter.Install(agent); err != nil {
		fatalf("install: %v", err)
		os.Exit(1)
	}

	fmt.Printf("%s for %s\n", ui.Success("✓ Tether installed"), ui.Bold(agent))
}

// cmdRun launches the Interactive Agent REPL (when no prompt is passed) or runs a prompt directly
func cmdRun(args []string) {
	var cfg harness.Config
	var promptParts []string
	var useTUI bool

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--tui":
			useTUI = true
		case "--provider", "-p":
			if i+1 < len(args) {
				cfg.Provider = args[i+1]
				i++
			}
		case "--model", "-m":
			if i+1 < len(args) {
				cfg.Model = args[i+1]
				i++
			}
		case "--api-key", "-k":
			if i+1 < len(args) {
				cfg.APIKey = args[i+1]
				i++
			}
		case "--base-url":
			if i+1 < len(args) {
				cfg.BaseURL = args[i+1]
				i++
			}
		case "--max-steps":
			if i+1 < len(args) {
				if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
					cfg.MaxSteps = n
				}
				i++
			}
		default:
			promptParts = append(promptParts, args[i])
		}
	}

	workspace, err := core.DetectWorkspace(".")
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}

	engine, err := core.NewEngine(workspace)
	if err != nil {
		fatalf("%v", err)
		os.Exit(1)
	}
	defer engine.Close()

	if cfg.APIKey != "" {
		resolved := harness.ResolveConfig(engine, cfg)
		_ = harness.SaveAPIKey(resolved.Provider, cfg.APIKey)
	}

	prompt := strings.TrimSpace(strings.Join(promptParts, " "))
	cfg.Version = version
	if prompt == "" {
		if useTUI || (ui.IsTerminal(os.Stdin) && ui.IsTerminalFile(os.Stdout) && os.Getenv("TETHER_LEGACY_REPL") != "1") {
			cfg.Runtime = "tui"
		} else {
			cfg.Runtime = "repl"
		}
	} else {
		cfg.Runtime = "cli"
	}

	runner := harness.NewRunner(engine, cfg)
	_ = runner.LoadThread(engine.SessionID)
	defer func() { _ = runner.Close() }()
	if prompt == "" {
		if useTUI || (ui.IsTerminal(os.Stdin) && ui.IsTerminalFile(os.Stdout) && os.Getenv("TETHER_LEGACY_REPL") != "1") {
			bridge := buildTUIBridge(runner, engine)
			if err := tui.RunTUI(context.Background(), os.Stdin, os.Stdout, workspace, strings.ToUpper(engine.GetMode()), engine.Branch, bridge); err != nil {
				fatalf("%v", err)
			}
			return
		}
		if err := runner.RunInteractive(context.Background(), os.Stdin); err != nil {
			fatalf("%v", err)
		}
		return
	}

	runner.SetAutoApprovePolicy(func(d mcp.Decision) bool {
		if d.Tool == "run_command" {
			if ok, _ := safety.IsReadOnlyCommand(d.Command); ok {
				return true
			}
			if ok, _ := safety.IsValidationCommand(d.Command); ok {
				return true
			}
		}
		return false
	})

	start := time.Now()
	out, err := runner.Run(context.Background(), prompt)
	if err != nil {
		// A failed run prints nothing after the answer, so mark it here too.
		fmt.Fprintln(os.Stderr, harness.DoneRule("failed", time.Since(start)))
		fatalf("harness: %v", err)
	}
	// Agent output is streamed verbatim: it may contain its own formatting.
	fmt.Println(out)
	// A one-shot run has the same problem as the REPL: the answer appears and
	// nothing says the turn is over. The REPL marks this inside runTurn, but
	// this path never enters it, so the mark is printed here instead.
	fmt.Println(harness.DoneRule("done", time.Since(start)))
}

func buildTUIBridge(runner *harness.Runner, engine *core.Engine) *tui.AgentBridge {
	runner.SetAutoApprovePolicy(runner.DefaultAutoApprovePolicy())
	return &tui.AgentBridge{
		Provider:       runner.ProviderName,
		Model:          runner.ModelName,
		Mode:           runner.ModeName,
		Branch:         func() string { return engine.Branch },
		NeedsAPIKey:    runner.NeedsAPIKey,
		SaveAPIKey:     runner.SaveProviderKey,
		ListKeys:       runner.ListKeysSummary,
		ProbeKeys:      runner.ProbeKeysSummary,
		SwitchModel:    runner.SwitchModel,
		SwitchProvider: runner.SwitchProvider,
		SwitchMode:     runner.SwitchMode,
		ClearHistory:   runner.ClearHistory,
		Undo:           runner.UndoTurn,
		StatusSummary:  runner.StatusSummary,
		TokensSummary:  runner.TokensSummary,
		UsageSummary:   runner.UsageObservatorySummary,
		InspectDB:      runner.InspectDBSummary,
		TelemetryBadge: runner.TelemetryBadge,
		Compact: func(ctx context.Context) (string, error) {
			res, err := runner.CondenseHistory(ctx, true)
			if err != nil {
				return "", err
			}
			if !res.Condensed {
				return "Conversation is already compact; nothing to condense.", nil
			}
			return fmt.Sprintf("Condensed %d older events into 5-slot summary (%d remaining).", res.CondensedCount, res.RemainingCount), nil
		},
		ExecuteCommand:  runner.ExecuteGatedCommand,
		RunPrompt:       runner.RunWithOutput,
		RunPromptStream: runner.RunWithOutputStream,
		RunSideChat:     runner.RunSideChat,
		ListModels: func() []tui.PickerOption {
			choices := runner.ListModels()
			out := make([]tui.PickerOption, len(choices))
			for i, c := range choices {
				out[i] = tui.PickerOption{Label: c.Label, Detail: c.Detail}
			}
			return out
		},
		ListProviders: func() []tui.PickerOption {
			choices := runner.ListProviders()
			out := make([]tui.PickerOption, len(choices))
			for i, c := range choices {
				out[i] = tui.PickerOption{Label: c.Label, Detail: c.Detail}
			}
			return out
		},
		BindApproval: func(askFn func(req tui.ApprovalRequest) int) {
			runner.SetAskPolicy(func(d mcp.Decision) (mcp.Verdict, bool) {
				target := d.Path
				if target == "" {
					target = d.Command
				}
				if target == "" {
					target = d.Label
				}
				risk, reason := safety.ClassifyRisk(d.Tool, target)
				if !d.ForceAsk && risk == safety.RiskLow {
					// e.g. temp/cache writes: not critical, no prompt.
					return mcp.VerdictOnce, true
				}
				var scopeHint string
				if d.Command != "" {
					if prefix := mcp.CommandPrefix(d.Command); prefix != "" {
						scopeHint = fmt.Sprintf("commands starting with %q", prefix)
					}
				} else if d.Path != "" {
					dir := filepath.ToSlash(filepath.Dir(d.Path))
					if dir == "." || dir == "/" || dir == "" {
						dir = filepath.ToSlash(d.Path)
					}
					scopeHint = fmt.Sprintf("changes under %q", dir)
				}
				diffRaw := d.FullPreview
				if diffRaw == "" {
					diffRaw = d.Preview
				}
				var diffLines []string
				if strings.TrimSpace(diffRaw) != "" {
					diffLines = strings.Split(strings.TrimRight(diffRaw, "\n"), "\n")
				}
				agentName := strings.TrimSpace(d.ActorName)
				if agentName == "" {
					agentName = "Main Agent"
				}
				choice := views.ApprovalOptionIndex(askFn(tui.ApprovalRequest{
					AgentName:      agentName,
					ActionType:     d.Tool,
					Target:         target,
					ScopeHint:      scopeHint,
					MainEvaluation: reason,
					DiffLines:      diffLines,
				}))
				switch choice {
				case views.ApprovalApproveAndRun:
					return mcp.VerdictOnce, true
				case views.ApprovalApproveFolder:
					return mcp.VerdictFolder, true
				case views.ApprovalApproveSession:
					return mcp.VerdictSession, true
				default:
					return mcp.VerdictReject, true
				}
			})
		},
	}
}

func printUsage() {
	fmt.Println(`tether — The Local-First Deterministic Substrate & Interactive AI Agent

Usage:
  tether                   Start interactive AI coding session (Aider / Claude Code style)
  tether --model <model>   Start interactive session with specific model (e.g. deepseek-reasoner)
  tether setup [--cli]     Stage 1 global setup: API key pool, 0-token probe, optional IDE MCP import
  tether init              Stage 2 project setup: initialize .tether/, .tether/ignore, & multi-stack settings
  tether web [--port N]    Start local authenticated Web UI server on 127.0.0.1 (--no-browser for SSH)
  tether status            Display real-time substrate dashboard & guardrail state
  tether mode [code|plan]  Inspect or switch active governance mode
  tether doctor [--fix]    Verify database, WAL, .tether/ignore, and credentials (read-only unless --fix)
  tether mcp <subcommand>  Manage external MCP servers (add|import|list|test|enable|disable|remove|tools)
  tether mcp serve         Start MCP server over stdio [Deferred / Legacy Bridge]
  tether hook <event>      Handle lifecycle hook event (PreInvocation|PreToolUse|PostToolUse)
  tether install [agent]   Wire tether into agent config (agy|claude|codex|cursor|windsurf|cline|roo|opencode|all)
  tether version           Show version
  tether help              Show this help`)
}
