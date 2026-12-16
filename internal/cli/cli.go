// Package cli is the command line entrypoint of Smart Agents Memory.
//
// It parses the arguments, calls the use cases and prints the result. All
// the behaviour lives in the application layer, so another entrypoint — an
// MCP server, for instance — can serve the same use cases.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lindoelio/smart-agents-memory/internal/app"
	"github.com/lindoelio/smart-agents-memory/internal/config"
	llmopenai "github.com/lindoelio/smart-agents-memory/internal/llm/openai"
	"github.com/lindoelio/smart-agents-memory/internal/mcp"
	"github.com/lindoelio/smart-agents-memory/internal/version"
)

// legacyFlags maps the flags of the previous release to the current ones,
// so the muscle memory of an old script gets a pointer instead of a wall.
var legacyFlags = map[string]string{
	"--escopo":  "--scope",
	"--titulo":  "--title",
	"--corpo":   "--body",
	"--projeto": "--project",
	"--fonte":   "--source",
}

// showVersion tells the command line to print the version and stop.
var showVersion bool

// Run executes one invocation and returns the exit code.
func Run(ctx context.Context, args []string, out, errOut io.Writer) int {
	opts := config.Options{}
	global := flag.NewFlagSet(version.Name, flag.ContinueOnError)
	global.SetOutput(errOut)
	global.Usage = func() { printUsage(out) }
	registerGlobals(global, &opts)

	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(out)
			return 0
		}
		return 2
	}

	// The version is asked for before anything else: it must work
	// without a store, a configuration, or a network.
	if showVersion {
		fmt.Fprintln(out, version.Version)
		return 0
	}

	rest := global.Args()
	if len(rest) == 0 {
		printUsage(out)
		return 0
	}

	command, commandArgs := rest[0], rest[1:]
	if command == "help" {
		printUsage(out)
		return 0
	}
	if command == "version" {
		fmt.Fprintln(out, version.Version)
		return 0
	}

	if legacy := legacyHints(commandArgs); legacy != "" {
		fmt.Fprintln(errOut, legacy)
		return 2
	}

	switch command {
	case "search":
		return cmdSearch(ctx, opts, commandArgs, out, errOut)
	case "brief":
		return cmdBrief(ctx, opts, commandArgs, out, errOut)
	case "add":
		return cmdAdd(ctx, opts, commandArgs, out, errOut)
	case "pin":
		return cmdSetPinned(ctx, opts, commandArgs, true, out, errOut)
	case "unpin":
		return cmdSetPinned(ctx, opts, commandArgs, false, out, errOut)
	case "prune-worktrees":
		return cmdPruneWorktrees(ctx, opts, commandArgs, out, errOut)
	case "recall":
		return cmdRecall(ctx, opts, commandArgs, out, errOut)
	case "mcp":
		return cmdMCP(ctx, opts, commandArgs, out, errOut)
	case "dream":
		return cmdDream(ctx, opts, commandArgs, out, errOut)
	case "extract":
		return cmdExtract(ctx, opts, commandArgs, out, errOut)
	case "watch":
		return cmdWatch(ctx, opts, commandArgs, out, errOut)
	case "sync":
		return cmdSync(ctx, opts, commandArgs, out, errOut)
	case "log":
		return cmdLog(ctx, opts, commandArgs, out, errOut)
	case "index":
		return cmdIndex(ctx, opts, commandArgs, out, errOut)
	case "install":
		return cmdInstall(ctx, opts, commandArgs, out, errOut)
	case "doctor":
		return cmdDoctor(ctx, opts, commandArgs, out, errOut)
	case "path":
		return cmdPath(opts, commandArgs, out, errOut)
	case "migrate":
		return cmdMigrate(ctx, opts, commandArgs, out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown command %q\n\n", command)
		printUsage(errOut)
		return 2
	}
}

// build resolves the configuration and opens the application.
func build(opts config.Options, out, errOut io.Writer) (*app.App, error) {
	cfg, configPath, err := config.Resolve(opts)
	if err != nil {
		return nil, err
	}
	a, err := app.New(cfg, configPath, out, errOut)
	if err != nil {
		return nil, err
	}
	// The client is opt-in: the toggle, a base URL or a model enables it.
	// An ambient API-key variable alone does not, so a key exported for
	// another tool never turns a local command into a network call.
	if cfg.LLMEnabled || cfg.LLMBaseURL != "" || cfg.LLMModel != "" {
		client := llmopenai.New(cfg.LLMBaseURL, cfg.LLMModel, cfg.LLMKeyEnv)
		client.SessionID = cfg.LLMSessionID
		a.LLM = client
	}
	return a, nil
}

// registerGlobals adds the global flags to a flag set.
//
// The current value is the default: the global flags are parsed once before
// the command, and again by the command itself, and the second parse must
// not wipe what the first one found.
func registerGlobals(fs *flag.FlagSet, opts *config.Options) {
	fs.BoolVar(&showVersion, "version", false, "print the version and exit")
	fs.StringVar(&opts.Vault, "vault", opts.Vault, "storage gateway: obsidian (default), disk, sqlite")
	fs.StringVar(&opts.MemoryHome, "memory-home", opts.MemoryHome, "root of the store")
	fs.StringVar(&opts.ConfigPath, "config", opts.ConfigPath, "configuration file")
	fs.StringVar(&opts.Database, "database", opts.Database, "database of the sqlite gateway")
}

// newFlagSet builds a flag set for a command, with the global flags too.
func newFlagSet(name string, out, errOut io.Writer, opts *config.Options) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	registerGlobals(fs, opts)
	return fs
}

// legacyHints returns the pointer for a legacy flag, when there is one.
func legacyHints(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name := "--" + strings.TrimLeft(a, "-")
		if repl, ok := legacyFlags[name]; ok {
			return fmt.Sprintf("unknown flag %s; did you mean %s?", name, repl)
		}
	}
	return ""
}

// cmdSearch searches the corpus.
func cmdSearch(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("search", out, errOut, &opts)
	limit := fs.Int("limit", 30, "maximum number of results")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	query := strings.TrimSpace(fs.Arg(0))
	if query == "" {
		fmt.Fprintln(errOut, "error: a query is required")
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	return searchAndPrint(ctx, a, query, *limit, out, errOut)
}

// searchAndPrint runs a search and prints its matches.
func searchAndPrint(ctx context.Context, a *app.App, query string, limit int, out, errOut io.Writer) int {
	hits, err := a.Search(ctx, query, limit)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if len(hits) == 0 {
		fmt.Fprintf(out, "nothing found for %q\n", query)
		return 0
	}
	shown := hits
	omitted := 0
	if len(shown) > limit {
		omitted = len(shown) - limit
		shown = shown[:limit]
	}
	for _, hit := range shown {
		if hit.Line > 0 {
			fmt.Fprintf(out, "%s:%d: %s\n", hit.Path, hit.Line, strings.TrimSpace(hit.Text))
			continue
		}
		fmt.Fprintf(out, "%s: %s\n", hit.Path, strings.TrimSpace(hit.Text))
	}
	if omitted > 0 {
		fmt.Fprintf(out, "\n(%d more matches omitted)\n", omitted)
	}
	return 0
}

// cmdBrief prints the context package.
func cmdBrief(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("brief", out, errOut, &opts)
	project := fs.String("project", "", "repository slug of a project")
	worktree := fs.String("worktree", "", "worktree id of a project")
	global := fs.Bool("global", false, "disable repository auto-detection")
	query := fs.String("query", "", "also search for this")
	limit := fs.Int("limit", 20, "maximum number of results")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	projectExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "project" {
			projectExplicit = true
		}
	})
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	text, err := a.Brief(ctx, app.BriefOptions{
		Project:         *project,
		Worktree:        *worktree,
		Global:          *global,
		ProjectExplicit: projectExplicit,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if text != "" {
		fmt.Fprintln(out, text)
	}
	if *query != "" {
		return searchAndPrint(ctx, a, *query, *limit, out, errOut)
	}
	return 0
}

// cmdAdd records one durable memory.
func cmdAdd(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("add", out, errOut, &opts)
	scope := fs.String("scope", "lesson", "user, lesson, project or reference")
	title := fs.String("title", "", "title of the entry")
	body := fs.String("body", "", "content of the entry")
	source := fs.String("source", "", "where the entry came from")
	native := fs.String("native", "", "minimax-user, minimax-agent or qwen")
	tags := fs.String("tags", "", "comma separated keywords")
	tier := fs.String("tier", "cold", "hot or cold")
	description := fs.String("description", "", "the one line a runtime injects")
	reason := fs.String("reason", "", "why the entry was recorded")
	category := fs.String("category", "", "semantic category")
	scenarios := &stringListFlag{}
	fs.Var(scenarios, "scenario", "usage scenario (repeatable or comma separated)")
	pinned := fs.Bool("pinned", false, "protect the entry from automated edits")
	team := fs.Bool("team", false, "write to the Git-backed team memory")
	project := fs.String("project", "", "repository slug of the project")
	worktree := fs.String("worktree", "", "worktree id, or auto")
	force := fs.Bool("force", false, "write even when the title already exists")
	allow := fs.Bool("allow-other-language", false, "skip the English-default warning")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*title) == "" {
		fmt.Fprintln(errOut, "error: --title is required")
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if !*team {
		if err := a.RequireStore(ctx); err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
	}
	message, err := a.Add(ctx, app.AddOptions{
		Scope:              *scope,
		Title:              *title,
		Body:               *body,
		Source:             *source,
		Native:             *native,
		Tier:               *tier,
		Description:        *description,
		Reason:             *reason,
		Tags:               splitTags(*tags),
		Category:           *category,
		UsageScenarios:     splitScenarios(scenarios.values),
		Pinned:             *pinned,
		Project:            *project,
		Worktree:           worktreeValue(*worktree),
		WorktreeAuto:       *worktree == "auto",
		Team:               *team,
		Force:              *force,
		AllowOtherLanguage: *allow,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	fmt.Fprintln(out, message)
	return 0
}

// cmdSetPinned protects or releases one entry.
func cmdSetPinned(ctx context.Context, opts config.Options, args []string, pinned bool, out, errOut io.Writer) int {
	name := "pin"
	if !pinned {
		name = "unpin"
	}
	fs := newFlagSet(name, out, errOut, &opts)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	title := strings.TrimSpace(fs.Arg(0))
	if title == "" {
		fmt.Fprintln(errOut, "error: a title is required")
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	message, err := a.SetPinned(ctx, title, pinned)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	fmt.Fprintln(out, message)
	return 0
}

// cmdPruneWorktrees cleans memories scoped to worktrees that no longer exist.
func cmdPruneWorktrees(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("prune-worktrees", out, errOut, &opts)
	apply := fs.Bool("apply", false, "remove the stale scopes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	report, err := a.PruneWorktrees(ctx, app.PruneWorktreesOptions{Apply: *apply})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	count := 0
	for _, e := range report.Entries {
		fmt.Fprintf(out, "entry: %s@%s :: %s\n", e.Project, e.Worktree, e.Title)
		count++
	}
	for _, name := range report.Notes {
		fmt.Fprintf(out, "note: %s\n", name)
		count++
	}
	for _, e := range report.Protected {
		reason := "pinned"
		if !e.Pinned {
			reason = "hot"
		}
		fmt.Fprintf(out, "protected: %s@%s :: %s (%s)\n", e.Project, e.Worktree, e.Title, reason)
	}
	for _, name := range report.ProtectedNotes {
		fmt.Fprintf(out, "protected note: %s\n", name)
	}
	if count == 0 {
		if len(report.Protected) > 0 {
			fmt.Fprintf(out, "\nnothing removable; %d protected item(s).\n", len(report.Protected))
		} else {
			fmt.Fprintln(out, "nothing to prune")
		}
		return 0
	}
	if !*apply {
		fmt.Fprintf(out, "\n%d stale item(s). run again with --apply to remove them.\n", count)
	}
	return 0
}

// cmdRecall reads the memory tree, a subtree, refs or a ranked query.
func cmdRecall(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("recall", out, errOut, &opts)
	treeMode := fs.Bool("tree", false, "return the memory tree router")
	category := fs.String("category", "", "category list, comma separated")
	ref := fs.String("ref", "", "memory refs, comma separated")
	query := fs.String("query", "", "rank memories by this query")
	llmSelect := fs.Bool("llm", false, "let the configured llm select the ranked refs")
	limit := fs.Int("limit", 5, "maximum number of ranked memories")
	maxChars := fs.Int("max-chars", 12000, "maximum output characters")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	result, err := a.Recall(ctx, app.RecallOptions{
		Tree:       *treeMode,
		Categories: splitList(*category),
		Refs:       splitList(*ref),
		Query:      *query,
		Limit:      *limit,
		MaxChars:   *maxChars,
		LLM:        *llmSelect,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if result.Text != "" {
		fmt.Fprintln(out, result.Text)
	}
	return 0
}

// cmdMCP serves the JSON-RPC protocol over stdin/stdout.
func cmdMCP(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("mcp", out, errOut, &opts)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, io.Discard, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := mcp.NewServer(a).Serve(ctx, os.Stdin, out); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	return 0
}

// cmdDream consolidates the cold corpus.
func cmdDream(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("dream", out, errOut, &opts)
	dryRun := fs.Bool("dry-run", false, "report without writing")
	deterministic := fs.Bool("deterministic-only", false, "skip the llm pass")
	minDirty := fs.Int("min-dirty", 0, "minimum dirty mutations")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	report, err := a.Dream(ctx, app.DreamOptions{
		DryRun: *dryRun, DeterministicOnly: *deterministic, MinDirty: *minDirty,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	suffix := ""
	if report.DryRun {
		suffix = " (dry run)"
	}
	fmt.Fprintf(out, "dream: merged=%d updated=%d deleted=%d backfilled=%d%s\n",
		report.Merged, report.Updated, report.Deleted, report.Backfilled, suffix)
	return 0
}

// cmdExtract runs one post-turn extraction.
func cmdExtract(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("extract", out, errOut, &opts)
	_ = fs.Bool("stdin", false, "read the transcript from stdin")
	transcript := fs.String("transcript", "", "transcript file")
	sessionID := fs.String("session-id", "", "session identifier")
	cwd := fs.String("cwd", "", "working directory for project scope")
	dryRun := fs.Bool("dry-run", false, "report without writing")
	autoDream := fs.Bool("auto-dream", false, "run dream when the dirty threshold is reached")
	quiet := fs.Bool("quiet", false, "print nothing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	content := ""
	fromStdin := strings.TrimSpace(*transcript) == ""
	if !fromStdin {
		data, err := os.ReadFile(*transcript)
		if err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
		content = string(data)
	} else {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
		content = string(data)
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if a.LLM == nil {
		fmt.Fprintln(errOut, "error: extraction needs an LLM client")
		return 1
	}
	// One stdin payload is one finished turn. Without a session identifier
	// there is nothing to resume, and a cursor would hide the next payload.
	// A file or an explicit --session-id keeps the cursor semantics.
	report, err := a.Extract(ctx, app.ExtractOptions{
		Transcript: content, TranscriptPath: *transcript, SessionID: *sessionID,
		OneShot: fromStdin && strings.TrimSpace(*sessionID) == "",
		CWD:     *cwd, DryRun: *dryRun, AutoDream: *autoDream,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if *quiet {
		return 0
	}
	if report.SkippedReason != "" {
		fmt.Fprintf(out, "skipped: %s\n", report.SkippedReason)
	} else if *dryRun {
		fmt.Fprintf(out, "extracted: candidates=%d accepted=%d (dry run)\n", report.Candidates, report.Accepted)
	} else {
		fmt.Fprintf(out, "extracted: candidates=%d added=%d\n", report.Candidates, report.Added)
	}
	for _, skipped := range report.Skipped {
		fmt.Fprintln(out, "skipped: "+skipped)
	}
	if report.Dream != nil {
		fmt.Fprintf(out, "dream: merged=%d updated=%d deleted=%d backfilled=%d\n",
			report.Dream.Merged, report.Dream.Updated, report.Dream.Deleted, report.Dream.Backfilled)
	}
	return 0
}

// cmdSync reads the transcript artifacts that changed since the last run.
func cmdSync(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("sync", out, errOut, &opts)
	dryRun := fs.Bool("dry-run", false, "report without calling the model or writing state")
	backfill := fs.Bool("backfill", false, "process existing history instead of seeding it")
	since := fs.String("since", "", "only process files modified within this duration (for example 7d or 24h)")
	source := fs.String("source", "", "run only one source")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	quiet := fs.Bool("quiet", false, "print nothing")
	maxBytes := fs.Int64("max-bytes", 0, "maximum bytes read from one file in this run")
	autoDream := fs.Bool("auto-dream", false, "run dream when the dirty threshold is reached")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	sinceDuration, err := parseSince(*since)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	report, err := a.Sync(ctx, app.SyncOptions{
		DryRun: *dryRun, Backfill: *backfill, Since: sinceDuration,
		SourceID: *source, MaxBytes: *maxBytes, AutoDream: *autoDream,
	})
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	for _, warning := range report.Errors {
		fmt.Fprintln(errOut, "warning: "+warning)
	}
	if *quiet {
		if len(report.Errors) > 0 {
			return 1
		}
		return 0
	}
	if *asJSON {
		if err := json.NewEncoder(out).Encode(report); err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
	} else if report.Seeded {
		fmt.Fprintf(out, "sync: seeded=%d sources=%d\n", report.Files, report.Sources)
	} else {
		fmt.Fprintf(out, "sync: sources=%d files=%d changed=%d turns=%d candidates=%d added=%d skipped=%d migrated=%d redacted=%d errors=%d\n",
			report.Sources, report.Files, report.Changed, report.Turns, report.Candidates,
			report.Added, report.Skipped, report.Migrated, report.Redacted, len(report.Errors))
	}
	if len(report.Errors) > 0 {
		return 1
	}
	return 0
}

func parseSince(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	if strings.HasSuffix(value, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(value, "d"))
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("invalid duration %q", value)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("invalid duration %q", value)
	}
	return duration, nil
}

// cmdWatch keeps the old entrypoint as a deprecated alias of sync.
func cmdWatch(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("watch", out, errOut, &opts)
	once := fs.Bool("once", false, "scan once and exit")
	interval := fs.Duration("interval", 5*time.Minute, "scan interval")
	autoDream := fs.Bool("auto-dream", false, "run dream when the dirty threshold is reached")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fmt.Fprintln(errOut, "warning: watch is deprecated; use sync")
	if *once {
		return cmdSync(ctx, opts, []string{"--auto-dream=" + strconv.FormatBool(*autoDream)}, out, errOut)
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	run := func() {
		report, err := a.Sync(ctx, app.SyncOptions{AutoDream: *autoDream})
		if err != nil {
			fmt.Fprintln(errOut, "warning: "+err.Error())
			return
		}
		for _, warning := range report.Errors {
			fmt.Fprintln(errOut, "warning: "+warning)
		}
	}
	run()
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
			run()
		}
	}
}

// cmdLog prints the write log.
func cmdLog(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("log", out, errOut, &opts)
	limit := fs.Int("limit", 20, "maximum number of lines")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	lines, err := a.Log(ctx, *limit)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	return 0
}

// cmdIndex reconciles the corpus with the native projections.
func cmdIndex(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("index", out, errOut, &opts)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if err := a.RequireStore(ctx); err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	report, err := a.Index(ctx)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	index := report.IndexPath
	if index == "" {
		index = "index"
	}
	fmt.Fprintf(out, "index: %s (%d entries)\n", index, report.Entries)
	if report.Imported > 0 {
		fmt.Fprintf(out, "  imported from native: %d\n", report.Imported)
	}
	if report.Updated > 0 {
		fmt.Fprintf(out, "  updated from native: %d\n", report.Updated)
	}
	if report.Exported > 0 {
		fmt.Fprintf(out, "  projected to native: %d\n", report.Exported)
	}
	if report.Imported == 0 && report.Updated == 0 && report.Exported == 0 {
		fmt.Fprintln(out, "  nothing to reconcile")
	}
	return 0
}

// cmdInstall links the tools to the store.
func cmdInstall(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("install", out, errOut, &opts)
	hooks := fs.Bool("hooks", false, "materialize the experimental post-turn hook script")
	scheduler := fs.Bool("scheduler", false, "install the periodic sync scheduler")
	noScheduler := fs.Bool("no-scheduler", false, "remove the periodic sync scheduler")
	interval := fs.Duration("interval", 0, "scheduler interval (default 5m)")
	dryRun := fs.Bool("dry-run", false, "print the scheduler without writing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dryRun && !*scheduler && !*noScheduler {
		fmt.Fprintln(errOut, "error: --dry-run requires --scheduler or --no-scheduler")
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if !*dryRun {
		result, err := a.Install(ctx)
		if err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
		fmt.Fprintf(out, "store: %s\n", result.Store)
		for _, line := range result.Lines {
			fmt.Fprintln(out, "[ok] "+line)
		}
	}
	if *hooks && !*dryRun {
		_, lines, err := a.InstallHooks()
		if err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
		for _, line := range lines {
			fmt.Fprintln(out, "[hook] "+line)
		}
	}
	if *scheduler || *noScheduler {
		runInterval := *interval
		if runInterval <= 0 && a.Cfg.SyncInterval != "" {
			if parsed, err := time.ParseDuration(a.Cfg.SyncInterval); err == nil {
				runInterval = parsed
			}
		}
		result, err := a.ConfigureScheduler(app.SchedulerOptions{
			Interval: runInterval, DryRun: *dryRun, Remove: *noScheduler,
		})
		if err != nil {
			fmt.Fprintln(errOut, "error: "+err.Error())
			return 1
		}
		for _, path := range result.Paths {
			fmt.Fprintln(out, "[scheduler] "+path)
		}
		for _, action := range result.Actions {
			fmt.Fprintln(out, "[scheduler] "+action)
		}
		if *dryRun {
			fmt.Fprint(out, result.Content)
		}
	}
	return 0
}

// cmdDoctor checks the installation.
func cmdDoctor(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("doctor", out, errOut, &opts)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	report, err := a.Doctor(ctx)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	for _, note := range report.Notes {
		fmt.Fprintln(out, note)
	}
	for _, problem := range report.Problems {
		fmt.Fprintln(errOut, problem)
	}
	if !report.OK() {
		fmt.Fprintf(errOut, "\n%d problem(s). run `smart-agents-memory index` and `smart-agents-memory install` to repair.\n", len(report.Problems))
		return 1
	}
	fmt.Fprintln(out, "\nno problems found")
	return 0
}

// cmdPath prints the root of the store.
func cmdPath(opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("path", out, errOut, &opts)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	fmt.Fprintln(out, a.Path())
	return 0
}

// cmdMigrate brings a legacy store to the current layout.
func cmdMigrate(ctx context.Context, opts config.Options, args []string, out, errOut io.Writer) int {
	fs := newFlagSet("migrate", out, errOut, &opts)
	apply := fs.Bool("apply", false, "make the changes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	a, err := build(opts, out, errOut)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	changes, err := a.Migrate(ctx, *apply)
	if err != nil {
		fmt.Fprintln(errOut, "error: "+err.Error())
		return 1
	}
	if len(changes) == 0 {
		fmt.Fprintln(out, "nothing to migrate")
		return 0
	}
	for _, change := range changes {
		fmt.Fprintf(out, "%s: %s\n", change.Path, change.Action)
	}
	if !*apply {
		fmt.Fprintf(out, "\n%d change(s). run again with --apply.\n", len(changes))
	}
	return 0
}

// worktreeValue maps the auto sentinel to an empty explicit id.
func worktreeValue(raw string) string {
	if raw == "auto" {
		return ""
	}
	return raw
}

// stringListFlag collects a repeatable flag.
type stringListFlag struct {
	values []string
}

func (f *stringListFlag) String() string { return strings.Join(f.values, ",") }

func (f *stringListFlag) Set(value string) error {
	f.values = append(f.values, value)
	return nil
}

// splitScenarios splits repeatable, comma separated scenario values.
func splitScenarios(values []string) []string {
	var out []string
	for _, value := range values {
		out = append(out, splitTags(value)...)
	}
	return out
}

// splitList splits a comma separated list.
func splitList(raw string) []string {
	return splitTags(raw)
}

// splitTags splits a comma separated list of keywords.
func splitTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// printUsage prints the help of the product.
func printUsage(out io.Writer) {
	fmt.Fprintf(out, `%s — shared memory for AI agents.

One corpus, many harnesses: the memory lives in a single store, every tool
reads it in the format it expects, and the CLI is the only way to write it.

Usage:
  %s [global flags] <command> [flags]

Commands:
  search <query>       search the corpus
  brief                the profile, the rules, and optionally a project
  add                  record one durable memory
  pin <title>          protect an entry from automated edits
  unpin <title>        release an entry
  prune-worktrees      remove memories scoped to deleted worktrees
  recall               memory tree, subtree, refs or ranked query
  mcp                  serve the MCP tools over stdin/stdout
  dream                consolidate the cold memory
  extract              extract durable facts from a transcript
  sync                 capture new turns from the harness transcripts
  watch                deprecated alias of sync
  log                  the write log, newest first
  index                reconcile the corpus with the native projections
  install              link the tools to the store
  doctor               check the links, the projections and the store
  path                 print the root of the store
  migrate              bring a legacy store to the current layout
  version              print the version

Global flags:
  --version                print the version and exit
  --vault <name>           storage gateway: obsidian (default), disk, sqlite
  --memory-home <path>     root of the store
  --config <path>          configuration file
  --database <path>        database of the sqlite gateway

Environment:
  %s          root of the store
  %s      backend
  %s   source recorded on new entries

Examples:
  %s search "neon"
  %s brief --project my-project
  %s add --scope lesson --title "Short title" --body "Rule... Why..."
  %s add --scope lesson --team --title "Shared rule" --body "..."
  %s pin "Short title"
  %s prune-worktrees
  %s recall --tree
  %s dream --deterministic-only
  %s install --hooks
`, version.Name, version.Name,
		config.EnvHome, config.EnvVault, config.EnvSource,
		version.Name, version.Name, version.Name, version.Name, version.Name, version.Name, version.Name, version.Name, version.Name)
}
