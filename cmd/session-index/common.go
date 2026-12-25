package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/hooks"
	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/search"
	"github.com/wamra/session-index/internal/store"
	tokuse "github.com/wamra/session-index/internal/usage"
	"golang.org/x/term"
)

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func envOr(key, def string) string {
	if v := config.WithLegacy(os.Getenv)(key); v != "" {
		return v
	}
	return def
}

// filePaths reads only the "paths" section of config.json, so a mistake in
// the embed or summarize sections cannot move the archive. A file that is not
// valid JSON is an error: opening the archive refuses rather than falling back
// to the default location.
func filePaths() (config.Paths, error) {
	p, _, err := config.LoadPaths(configPath())
	return p, err
}

// resolvedPaths is the effective paths: environment over config.json over default.
func resolvedPaths() config.Paths {
	fp, _ := filePaths() // a broken file is reported by openStoreWith
	return config.Config{Paths: fp}.ResolvePaths(homeDir(), os.Getenv)
}

// applyKeyDir hands paths.key_dir of config.json to the keys package.
func applyKeyDir() {
	fp, _ := filePaths()
	if fp.KeyDir == "" {
		keys.SetDir("")
		return
	}
	keys.SetDir(config.Config{Paths: config.Paths{KeyDir: fp.KeyDir}}.ResolvePaths(homeDir(), func(string) string { return "" }).KeyDir)
}

func dbPath() string { return resolvedPaths().DB }

func defaultRoot() string { return resolvedPaths().Root }

// configPath is the config file location (SESSION_INDEX_CONFIG or
// ~/.config/session-index/config.json).
func configPath() string { return config.Path(homeDir(), os.Getenv) }

// presetSettingsFiles are the Claude Code settings files the plugin's saved
// "preset" option is read from (tests replace it).
var presetSettingsFiles = func() []string { return pluginSettingsFiles(settingsPathDefault()) }

func init() {
	config.PluginOption = func(name string) string { return hooks.PluginOption(name, presetSettingsFiles()...) }
}

// loadConfig returns the effective (resolved, validated) configuration.
func loadConfig() (config.Config, error) {
	c, _, err := config.Load(configPath(), os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	c = c.Resolved()
	if err := c.Validate(); err != nil {
		return config.Config{}, fmt.Errorf("config %s: %w", configPath(), err)
	}
	search.SetTuning(c.Search.DefaultK, c.Search.RRFK, time.Duration(c.Search.EmbedTimeoutMS)*time.Millisecond, c.Search.MaxTerms)
	ingest.SetBackoff(time.Duration(c.Ingest.BackoffSeconds) * time.Second)
	if err := tokuse.SetPricing(c.Pricing); err != nil {
		return config.Config{}, fmt.Errorf("config %s: %w", configPath(), err)
	}
	return c, nil
}

// newEmbedder builds the configured embedder. When the config leaves the
// vector size open (unknown model) and st is given, the archive's stored size
// is used.
func newEmbedder(cfg config.Config, st *store.Store) (provider.Embedder, error) {
	ec := cfg.Embed
	if ec.Dims == 0 && st != nil {
		if d, err := store.EffectiveVecDims(st.DB()); err == nil {
			ec.Dims = d
		}
	}
	return provider.NewEmbedder(ec)
}

// newSummarizer builds the configured summarizer; a non-empty model overrides
// summarize.model (the --model flag).
func newSummarizer(cfg config.Config, model string) (provider.Summarizer, error) {
	sc := cfg.Summarize
	if model != "" {
		sc.Model = model
	}
	return provider.NewSummarizer(sc)
}

func claudeDir() string { return resolvedPaths().ClaudeDir }

// ownProfile returns this machine's profile name (paths.profile when set,
// else the basename of the resolved
// ~/.claude) and the profiles directory (its parent). When ~/.claude is a
// plain directory (not under a profiles tree) the name is "default" and the
// profiles directory is empty, which disables peer discovery.
func ownProfile() (name, profilesDir string) {
	name, profilesDir = paths.Profiles(claudeDir())
	// paths.profile (or SESSION_INDEX_PROFILE) names this machine whatever
	// ~/.claude is: it keeps the name when ~/.claude stops being a link into
	// a profiles folder.
	if p := resolvedPaths().Profile; p != "" {
		if name == ".claude" {
			profilesDir = ""
		}
		return p, profilesDir
	}
	if name == ".claude" {
		return "default", ""
	}
	return name, profilesDir
}

// openStore opens the archive for archiving (ingest, sweep, backfill, hooks,
// restore, files, show, stats, repair, ...), creating its directory if missing,
// and backfills rows without a profile with the own profile name. It never
// fails on the embedder configuration: an invalid config file or a vector-size
// mismatch is noted on stderr and the archive's stored size is used. Only
// embed, summarize, search and doctor evaluate those checks (openStoreStrict).
func openStore() (*store.Store, error) {
	return openStoreWith(dbPath(), true, noteWriter)
}

// readRetryWindow bounds how long openReadOnly waits for a schema that a
// writer is still creating (a var so tests can shorten it).
var readRetryWindow = 2 * time.Second

// schemaChanged reports a SQLite "schema has changed" failure, which a reader
// gets when a writer alters the schema during its open.
func schemaChanged(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "schema has changed") || strings.Contains(s, "sqlite_schema")
}

// openReadOnlyOnce opens the archive read-only once and reads what is still
// to be upgraded; the store is nil when the open failed.
func openReadOnlyOnce(p string) (*store.Store, store.Upgrade, error) {
	st, err := store.OpenReadOnly(p)
	if err != nil {
		return nil, store.Upgrade{}, err
	}
	u, err := store.PendingUpgrade(context.Background(), st.DB())
	if err != nil {
		st.Close()
		return nil, store.Upgrade{}, err
	}
	return st, u, nil
}

// errNoArchive is returned by openReadOnly when there is no archive file: a
// read never creates one.
type errNoArchive struct{ path string }

func (e errNoArchive) Error() string {
	return fmt.Sprintf("no archive at %s yet; the first ingest creates it (run `session-index backfill`, or let the hooks archive a session)", e.path)
}

// openReadOnly opens the archive for a command that only reads it. It never
// creates, migrates or writes anything (store.OpenReadOnly: mode=ro,
// query_only; an encrypted archive is opened with its key, and a wrong key
// leaves the files alone). An archive that predates the current schema is
// refused with the command that upgrades it; a vec0 chunk_vec or full-text
// indexes awaiting a rebuild are read as they are, with a note on notes.
func openReadOnly(cmd string, notes io.Writer) (*store.Store, error) {
	p := dbPath()
	if _, err := os.Stat(p); err != nil {
		if os.IsNotExist(err) {
			return nil, errNoArchive{p}
		}
		return nil, err
	}
	// The first writer creates the schema and adds columns in separate steps,
	// so a reader that arrives meanwhile sees an incomplete one. Open again and
	// re-check for a short time before reporting it.
	var st *store.Store
	var u store.Upgrade
	deadline := time.Now().Add(readRetryWindow)
	for {
		var err error
		st, u, err = openReadOnlyOnce(p)
		retry := err != nil && schemaChanged(err)
		if err != nil && !retry {
			return nil, err
		}
		if err == nil && !u.Empty && len(u.Missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			break
		}
		if st != nil {
			st.Close()
		}
		time.Sleep(50 * time.Millisecond)
	}
	if u.Empty {
		st.Close()
		return nil, errNoArchive{p}
	}
	if len(u.Missing) > 0 {
		st.Close()
		return nil, fmt.Errorf("the archive %s lacks %s (an older version wrote it, or its creation was interrupted); %s only reads it, so run a writing command once to upgrade it (session-index sweep)", p, strings.Join(u.Missing, ", "), cmd)
	}
	if notes != nil {
		for _, n := range u.Notes {
			fmt.Fprintf(notes, "%s: note: %s; run session-index sweep (or embed) to upgrade\n", cmd, n)
		}
	}
	return st, nil
}

// deferVecConvert leaves the one-time conversion of a vec0 chunk_vec and the
// one-time FTS rebuild to a later open (see store.Opts.DeferVecConvert and
// DeferFTSRebuild). Hook ingest sets it: hooks are killed after 10 s, and the
// detached embed they start does both instead.
var deferVecConvert bool

// noteWriter receives the non-fatal notes of the lenient open (a var so tests
// can capture them).
var noteWriter io.Writer = os.Stderr

// openStoreStrict is openStore that fails on an invalid config or a
// configured vector size that differs from the archive's.
func openStoreStrict() (*store.Store, error) {
	return openStoreWith(dbPath(), false, nil)
}

// openStoreWith opens the archive with the configured embedder. A new archive
// gets chunk_vec at the configured size (auto-detected with one request only
// when the config leaves it open; if the provider cannot answer, a size guessed
// from the model name (provider.FallbackDims) or else 768, which never fails
// the open). An existing archive keeps its size. With notes == nil
// an invalid config is an error and, unless allowDimsChange, so is a different
// configured size (naming both values); with notes != nil (io.Discard to stay
// silent) an invalid config falls back to the defaults (never for a NEW archive,
// which is refused) and a mismatch is only noted.
func openStoreWith(p string, allowDimsChange bool, notes io.Writer) (*store.Store, error) {
	if _, err := filePaths(); err != nil {
		// The file is not valid JSON, so paths.db is unknown. Strict opens fail. Archiving
		// (notes set) carries on with the default location only when an archive already
		// exists there, so a broken file never creates a second archive.
		if notes == nil {
			return nil, err
		}
		if _, serr := os.Stat(dbPath()); serr != nil {
			return nil, fmt.Errorf("%w (and there is no archive at the default location %s to fall back to)", err, dbPath())
		}
		fmt.Fprintf(notes, "session-index: ignoring config.json, which is not valid JSON, and using the default archive location: %v\n", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	p = renameDatabase(p, notes)
	_, existing := os.Stat(p)
	cfg, err := loadConfig()
	if err != nil {
		if notes == nil || existing != nil {
			// strict, or nothing to fall back to: a new archive needs a valid
			// config to decide its vector size
			return nil, err
		}
		fmt.Fprintf(notes, "session-index: ignoring the embedder configuration to open the archive: %v\n", err)
		cfg = config.Config{}.Resolved()
	}
	emb, err := newEmbedder(cfg, nil)
	if err != nil {
		return nil, err
	}
	dims := emb.Dims()
	var probeErr error
	if existing != nil && dims == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, probeErr = emb.Embed(ctx, []string{"dimension probe"}, "")
		cancel()
		dims = emb.Dims()
	}
	if existing != nil && dims == 0 {
		// a new archive and the provider did not answer: size it from the model name
		// rather than the generic default
		dims = provider.FallbackDims(cfg.Embed.Model)
	}
	fpDims := dims
	if fpDims == 0 {
		fpDims = store.VecDim
	}
	fp := provider.Fingerprint(cfg.Embed.Provider, cfg.Embed.Model, fpDims, *cfg.Embed.DocPrefix)
	if probeErr != nil && notes != nil {
		fmt.Fprintf(notes, "session-index: creating chunk_vec with %d dims and fingerprint %s (provider probe failed: %v); set embed.dims, then run rebuild-derived\n", fpDims, fp, probeErr)
	}
	own, _ := ownProfile()
	st, err := store.OpenWith(p, store.Opts{
		Profile: own, Dims: dims, AllowDimsChange: allowDimsChange, Fingerprint: fp,
		DeferVecConvert: deferVecConvert, DeferFTSRebuild: deferVecConvert,
	})
	if err != nil {
		return nil, err
	}
	if sd, _ := store.VecDims(st.DB()); notes != nil && sd > 0 && dims > 0 && sd != dims {
		fmt.Fprintf(notes, "session-index: note: %v (using the archive's %d; embed and search will refuse until fixed)\n", &store.DimsMismatchError{Stored: sd, Config: dims}, sd)
	}
	return st, nil
}

// embedEndpoint and sumEndpoint describe where a provider is reached: the base
// URL, or the AWS region and profile for bedrock.
func embedEndpoint(c provider.EmbedConfig) string {
	return endpointOf(c.Provider, c.BaseURL, c.Region, c.Profile)
}

func sumEndpoint(c provider.SummarizeConfig) string {
	return endpointOf(c.Provider, c.BaseURL, c.Region, c.Profile)
}

// endpointField is the doctor's "base_url=..." (or "region=... profile=...").
func endpointField(p, base, region, profile string) string {
	if p != provider.Bedrock {
		return "base_url=" + base
	}
	s := "region=" + region
	if profile != "" {
		s += " profile=" + profile
	}
	return s
}

func endpointOf(p, base, region, profile string) string {
	if p != provider.Bedrock {
		return base
	}
	s := "AWS region " + region
	if region == "" {
		s = "AWS default region"
	}
	if profile != "" {
		s += ", profile " + profile
	}
	return s
}

// ssoCachePath matches the cached SSO token file the AWS SDK names in an error.
var ssoCachePath = regexp.MustCompile(`open \S*\.aws[/\\]sso[/\\]cache[/\\][0-9a-f]+\.json`)

// authLine renders the message for a rejected credential.
func authLine(err error, providerName, baseURL, keyEnv string) string {
	env := keyEnv
	state := "set"
	switch {
	case keyEnv == "":
		env, state = "api_key_env", "not configured"
	case os.Getenv(keyEnv) == "":
		state = "unset"
	}
	code := ""
	if c := provider.AuthCode(err); c != 0 {
		code = fmt.Sprintf(" (HTTP %d)", c)
	}
	where := providerName
	if baseURL != "" {
		where += " at " + baseURL
	}
	if providerName == provider.Bedrock {
		msg := err.Error()
		hint := "check the AWS credentials (environment, profile, SSO)"
		if strings.Contains(msg, "SSO") {
			// The SDK names the token-cache file in its message; say how to sign in instead.
			msg = ssoCachePath.ReplaceAllString(msg, "the cached SSO token")
			hint = "sign in again with `aws sso login` (add --profile NAME if you use a profile), then retry"
		}
		return fmt.Sprintf("authentication failed%s for %s: %s; %s", code, where, msg, hint)
	}
	return fmt.Sprintf("authentication failed%s for %s; check %s (%s)", code, where, env, state)
}

// closeWriter checkpoints the WAL (so the archive file is complete on its own)
// and closes the store. A busy checkpoint (another writer is active) is not
// an error: that writer checkpoints when it finishes.
func closeWriter(st *store.Store, errw io.Writer) {
	if err := st.Checkpoint(); err != nil && !errors.Is(err, store.ErrCheckpointBusy) {
		fmt.Fprintf(errw, "session-index: wal checkpoint: %v\n", err)
	}
	st.Close()
}

func binaryPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Abs(p)
}

// parseSince accepts 7d, 24h or YYYY-MM-DD.
func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if len(s) > 1 && (strings.HasSuffix(s, "d") || strings.HasSuffix(s, "h")) {
		if n, err := strconv.Atoi(s[:len(s)-1]); err == nil && n >= 0 {
			unit := time.Hour
			if s[len(s)-1] == 'd' {
				unit = 24 * time.Hour
			}
			return now.Add(-time.Duration(n) * unit), nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q (want 7d, 24h or YYYY-MM-DD)", s)
}

// resolveSession expands a unique session id prefix to the full id.
func resolveSession(ctx context.Context, db *sql.DB, id string) (string, error) {
	rows, err := db.QueryContext(ctx, `SELECT session_id FROM sessions WHERE session_id=? OR session_id LIKE ? ESCAPE '\' ORDER BY session_id LIMIT 3`,
		id, strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(id)+"%")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return "", err
		}
		if s == id {
			return s, nil
		}
		ids = append(ids, s)
	}
	switch len(ids) {
	case 0:
		return id, nil // let the caller report "not found" in its own words
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("session id prefix %q is ambiguous", id)
}

// metricsFor returns the recorder of st's metrics log (metrics.jsonl beside
// the archive): how the models and search perform, for `status` to report.
// It is nil, recording nothing, without an own archive or with
// SESSION_INDEX_METRICS=off.
func metricsFor(st *store.Store, errw io.Writer) *metrics.Recorder {
	if st == nil {
		return nil
	}
	r := metrics.New(filepath.Dir(st.Path()), "SESSION_INDEX_METRICS")
	if r != nil {
		r.Warn = func(m string) { fmt.Fprintln(errw, m) }
	}
	return r
}

// drainReport runs embed.Drain and prints the outcome. It returns the exit
// code: ErrLocked is success; provider.ErrDown is exit 0 unless strict.
func drainReport(ctx context.Context, st *store.Store, batch int, strict bool, out, errw io.Writer) int {
	code, _ := drainLocked(ctx, st, batch, strict, out, errw)
	return code
}

// drainLocked is drainReport that also reports whether another process held
// the embed lock (in which case nothing is printed).
//
// What the run complained about is kept beside the archive (embed.last), so
// status can name the failure of a background run nobody watched; a run
// without complaints removes it.
func drainLocked(ctx context.Context, st *store.Store, batch int, strict bool, out, errw io.Writer) (code int, locked bool) {
	var said strings.Builder
	code, locked = drainOnce(ctx, st, batch, strict, out, io.MultiWriter(errw, &said))
	if !locked {
		noteEmbedRun(st.Path(), strings.TrimSpace(said.String()))
	}
	return code, locked
}

// embedLastPath is where the last embed run's complaint is kept.
func embedLastPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "embed.last")
}

// noteEmbedRun records what an embed run complained about ("" removes the note).
func noteEmbedRun(dbPath, complaint string) {
	p := embedLastPath(dbPath)
	if complaint == "" {
		os.Remove(p)
		return
	}
	line, _, _ := strings.Cut(complaint, "\n")
	_ = os.WriteFile(p, []byte(time.Now().UTC().Format(time.RFC3339)+"\t"+line+"\n"), 0o600)
}

// lastEmbedComplaint reads the note noteEmbedRun left: when the run ended and
// what it said. ok is false when the last run had nothing to complain about.
func lastEmbedComplaint(dbPath string) (when, what string, ok bool) {
	b, err := os.ReadFile(embedLastPath(dbPath))
	if err != nil {
		return "", "", false
	}
	when, what, ok = strings.Cut(strings.TrimSpace(string(b)), "\t")
	return when, what, ok && what != ""
}

func drainOnce(ctx context.Context, st *store.Store, batch int, strict bool, out, errw io.Writer) (code int, locked bool) {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "embed: %v\n", err)
		return 1, false
	}
	emb, err := newEmbedder(cfg, st)
	if err != nil {
		fmt.Fprintf(errw, "embed: %v\n", err)
		return 1, false
	}
	limit, _ := cfg.Embed.DailyCap()
	wu := embed.Warmup{Mode: cfg.Warmup.Mode, Timeout: time.Duration(cfg.Warmup.TimeoutS) * time.Second, Model: cfg.Embed.Model, Where: embedEndpoint(cfg.Embed)}
	n, err := embed.DrainPrepared(metrics.With(ctx, metricsFor(st, errw)), st, emb, batch, limit, nil, wu)
	var capErr *embed.ErrDailyCap
	var missing *provider.MissingError
	var warmErr *provider.WarmError
	switch {
	case errors.As(err, &capErr):
		fmt.Fprintf(out, "embedded %d chunks; embed: %v (embed.max_items_per_day)\n", n, capErr)
		return 0, false
	case err == nil:
		fmt.Fprintf(out, "embedded %d chunks\n", n)
		return 0, false
	case errors.Is(err, embed.ErrLocked):
		return 0, true
	case errors.As(err, &missing):
		pending, _ := embed.ChunksPending(ctx, st)
		fmt.Fprintf(errw, "embed: model %s is not installed at %s; %d chunks stay pending\n", missing.Model, missing.Where, pending)
		if strict {
			return 1, false
		}
		return 0, false
	case errors.As(err, &warmErr):
		fmt.Fprintf(errw, "warning: embed: %v (server reachable, warmup.timeout_s is %d); chunks stay pending\n", warmErr, cfg.Warmup.TimeoutS)
		if strict {
			return 1, false
		}
		return 0, false
	case errors.Is(err, provider.ErrAuth):
		fmt.Fprintf(errw, "embed: %s; embedded %d chunks, rest stay pending\n", authLine(err, cfg.Embed.Provider, cfg.Embed.BaseURL, cfg.Embed.APIKeyEnv), n)
		return 1, false
	case errors.Is(err, provider.ErrDown):
		fmt.Fprintf(errw, "warning: %s unreachable at %s; embedded %d chunks, rest stay pending\n", cfg.Embed.Provider, embedEndpoint(cfg.Embed), n)
		if strict {
			return 1, false
		}
		return 0, false
	case errors.Is(err, embed.ErrFingerprintMismatch):
		fmt.Fprintln(errw, "embedder fingerprint mismatch: run `session-index rebuild-derived`")
		return 1, false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		fmt.Fprintf(out, "embedded %d chunks (stopped early)\n", n)
		return 0, false
	case errors.Is(err, embed.ErrEmbedderBroken):
		fmt.Fprintf(errw, "embedder is failing: %v\n", err)
		return 1, false
	default:
		fmt.Fprintf(errw, "embed: %v (embedded %d)\n", err, n)
		return 1, false
	}
}

// callerTag says who ran the command that writes to out, for the savings
// ledger: SESSION_INDEX_CALLER, else CLAUDECODE, else whether out is a terminal.
func callerTag(out io.Writer) string {
	f, ok := out.(*os.File)
	return metrics.Caller("SESSION_INDEX_CALLER", ok && term.IsTerminal(int(f.Fd())))
}
