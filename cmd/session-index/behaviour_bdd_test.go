package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/bddtest"
	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/summarize"
)

// Scenarios of the behaviour of summary outcomes, time limits, model
// readiness, follow-up work and run records (features_behaviour/*.feature).
// The ids and the gaps are checked by internal/bddtest.

func TestBehaviourScenarios(t *testing.T) {
	runner := bddtest.NewRunner()
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			runner.Install(sc) // first: a @gap scenario is skipped before anything is set up
			sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
				bw = newBehaveWorld(t)
				return ctx, nil
			})
			sc.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
				if bw != nil {
					bw.close()
					bw = nil
				}
				return ctx, nil
			})
			behaviourSteps(sc)
		},
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"features_behaviour"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
	runner.Check(t, "features_behaviour")
}

func behaviourSteps(sc *godog.ScenarioContext) {
	// --- the archive ---
	sc.Step(`^the archive is swept$`, func() error { return sweepStep(false) })
	sc.Step(`^the archive is swept and embedded$`, func() error { return sweepStep(true) })
	sc.Step(`^I sweep the archive( again)?$`, func(string) error { return checkExit(bw.run("sweep"), 0) })
	sc.Step(`^a binary tool-result file "([^"]+)" in the session$`, func(n string) error { return bw.writeBinary(n) })
	sc.Step(`^a session with (\d+) changed files$`, func(n int) error {
		sid := "55555555-5555-5555-5555-555555555555"
		p := filepath.Join(bw.root, "proj2", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(strings.Join(editLines(sid, n), "\n")+"\n"), 0o644)
	})
	sc.Step(`^the transcript of the session is deleted$`, func() error {
		return os.Remove(filepath.Join(bw.root, "proj", tsid+".jsonl"))
	})

	// --- running commands ---
	sc.Step(`^I run "(.*)"$`, func(line string) error { bw.run(strings.Fields(line)...); return nil })
	sc.Step(`^the exit code is (\d+)$`, func(n int) error { return bw.last.exitIs(n) })
	sc.Step(`^standard output contains "(.*)"$`, func(s string) error { return bw.last.stdoutHas(unq(s)) })
	sc.Step(`^standard output does not hold "(.*)"$`, func(s string) error {
		if strings.Contains(bw.last.out, s) {
			return fmt.Errorf("stdout must not hold %q:\n%s", s, bw.last.out)
		}
		return nil
	})
	sc.Step(`^standard error contains "(.*)"$`, func(s string) error { return bw.last.stderrHas(s) })
	sc.Step(`^standard error says once "(.*)"$`, func(s string) error {
		s = strings.ReplaceAll(s, "the model server", bw.oll.URL)
		if n := strings.Count(bw.last.err, s); n != 1 {
			return fmt.Errorf("stderr holds %q %d times, want once:\n%s", s, n, bw.last.err)
		}
		return nil
	})

	// --- the summaries table ---
	sc.Step(`^the summaries table holds (\d+) (ok|skipped|failed) rows?( with reason "([^"]*)")?$`, summariesHold)
	sc.Step(`^every failed row names the model "([^"]*)"$`, func(m string) error {
		n, err := bw.count(`SELECT count(*) FROM summaries WHERE status='failed' AND COALESCE(model,'') <> ?`, m)
		if err == nil && n != 0 {
			err = fmt.Errorf("%d failed rows do not name %q", n, m)
		}
		return err
	})
	sc.Step(`^no failed row has summary text$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM summaries WHERE status='failed' AND COALESCE(text,'') <> ''`)
		if err == nil && n != 0 {
			err = fmt.Errorf("%d failed rows hold text", n)
		}
		return err
	})
	sc.Step(`^(\d+) items are still waiting for a summary$`, func(want int) error {
		db, done, err := bw.readDB()
		if err != nil {
			return err
		}
		defer done()
		c, err := summarize.Count(context.Background(), db)
		if err != nil {
			return err
		}
		if got := c.PendingTool + c.PendingChange + c.PendingAsset; got != want {
			return fmt.Errorf("%d items pending (%+v), want %d", got, c, want)
		}
		return nil
	})
	sc.Step(`^I note the id of the skipped summary row$`, func() error {
		db, done, err := bw.readDB()
		if err != nil {
			return err
		}
		defer done()
		return db.QueryRow(`SELECT id FROM summaries WHERE status='skipped'`).Scan(&bw.noted)
	})
	sc.Step(`^the skipped summary row has the id I noted$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM summaries WHERE status='skipped' AND id=?`, bw.noted)
		if err == nil && n != 1 {
			err = fmt.Errorf("no skipped row has id %d any more", bw.noted)
		}
		return err
	})
	sc.Step(`^a failed summary with reason "([^"]*)" for the (changed file|text tool-result file)$`, func(reason, what string) error {
		col, tbl := "change_id", "file_changes"
		if what != "changed file" {
			col, tbl = "asset_id", "assets WHERE kind='tool-result' AND raw IS NOT NULL AND path LIKE '%.txt'"
		}
		from := tbl
		if !strings.Contains(from, "WHERE") {
			from += " WHERE 1=1"
		}
		return bw.exec(`INSERT INTO summaries(`+col+`, text, model, created_at, status, fail_reason)
			SELECT id, '', 'ollama:gemma4:e4b', '2026-01-01T00:00:00Z', 'failed', ? FROM `+from+` LIMIT 1`, reason)
	})

	// --- status ---
	sc.Step(`^the status count "([^"]+)" is (\d+)$`, func(key string, want int) error {
		ix, err := bw.statusIndex()
		if err != nil {
			return err
		}
		counts, _ := ix["counts"].(map[string]any)
		got, ok := counts[key].(float64)
		if !ok && want == 0 {
			return nil
		}
		if !ok || int(got) != want {
			return fmt.Errorf("counts[%s] = %v, want %d (%v)", key, counts[key], want, counts)
		}
		return nil
	})
	sc.Step(`^the "([^"]+)" stage has (\d+) skipped and (\d+) failed$`, func(id string, skipped, failed int) error {
		ix, err := bw.statusIndex()
		if err != nil {
			return err
		}
		stages, _ := ix["stages"].([]any)
		for _, s := range stages {
			m, _ := s.(map[string]any)
			if m["id"] != id {
				continue
			}
			sk, _ := m["skipped"].(float64)
			fl, _ := m["failed"].(float64)
			if int(sk) != skipped || int(fl) != failed {
				return fmt.Errorf("stage %s has %v skipped and %v failed, want %d and %d", id, sk, fl, skipped, failed)
			}
			return nil
		}
		return fmt.Errorf("no stage %q in %v", id, stages)
	})
	sc.Step(`^the status has an "([^"]+)" check "([^"]+)" that says "([^"]+)"$`, func(sev, name, text string) error {
		ix, err := bw.statusIndex()
		if err != nil {
			return err
		}
		checks, _ := ix["checks"].([]any)
		for _, c := range checks {
			m, _ := c.(map[string]any)
			if fmt.Sprint(m["name"]) == name {
				if fmt.Sprint(m["status"]) != sev || !strings.Contains(fmt.Sprint(m["detail"]), text) {
					return fmt.Errorf("check %s is %v", name, m)
				}
				return nil
			}
		}
		return fmt.Errorf("no check %q in %v", name, checks)
	})
	sc.Step(`^the "([^"]+)" line of the status says "([^"]+)" and does not say "([^"]+)"$`, func(label, yes, no string) error {
		for _, l := range strings.Split(bw.last.out, "\n") {
			if strings.Contains(l, label) {
				if !strings.Contains(l, yes) || strings.Contains(l, no) {
					return fmt.Errorf("the %s line is %q", label, l)
				}
				return nil
			}
		}
		return fmt.Errorf("no %s line in:\n%s", label, bw.last.out)
	})
	sc.Step(`^no attention item mentions "([^"]+)"$`, func(text string) error {
		return attentionStep(text, "", false)
	})
	sc.Step(`^an attention item says "([^"]+)" and suggests "([^"]+)"$`, func(text, cmd string) error {
		return attentionStep(text, cmd, true)
	})
	sc.Step(`^an attention item says "([^"]+)" and "([^"]+)"$`, func(a, b string) error {
		return attentionStep(a, "", true, b)
	})

	// --- migration ---
	sc.Step(`^an archive written before the summary state existed, holding a finished summary, a parked failure "([^"]*)" and a binary marker$`, func(reason string) error {
		bw.run("sweep")
		return bw.execAll(
			`DELETE FROM summaries`,
			`DELETE FROM migrations WHERE id=4`,
			`ALTER TABLE summaries DROP COLUMN status`,
			`ALTER TABLE summaries DROP COLUMN fail_reason`,
			`INSERT INTO summaries(text, model, created_at) VALUES('a summary', 'ollama:m', '2026-01-01T00:00:00Z')`,
			`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:`+reason+`', '2026-01-01T00:00:00Z')`,
			`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:binary', '2026-01-01T00:00:00Z')`,
		)
	})
	sc.Step(`^the summary rows read "([^"]*)", "([^"]*)" and "([^"]*)"$`, func(a, b, c string) error {
		db, done, err := bw.readDB()
		if err != nil {
			return err
		}
		defer done()
		rows, err := db.Query(`SELECT status || '|' || COALESCE(fail_reason,'') || '|' || COALESCE(model,'') || '|' || text FROM summaries ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			got = append(got, v)
		}
		if strings.Join(got, ";") != a+";"+b+";"+c {
			return fmt.Errorf("rows %q, want %q", got, []string{a, b, c})
		}
		return nil
	})
	sc.Step(`^migration 4 is recorded as breaking$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM migrations WHERE id=4 AND breaking=1`)
		if err == nil && n != 1 {
			err = fmt.Errorf("migration 4 is not recorded as breaking")
		}
		return err
	})
	sc.Step(`^the archive records a breaking migration from a newer version$`, func() error {
		st, err := store.Open(dbPath())
		if err != nil {
			return err
		}
		defer st.Close()
		_, err = st.DB().Exec(`INSERT INTO migrations(id,name,breaking,applied_at) VALUES(9002,'later, breaking',1,'x')`)
		return err
	})
	sc.Step(`^the archive still has no summary state columns$`, func() error {
		db, done, err := bw.readDB()
		if err != nil {
			return err
		}
		defer done()
		if store.HasSummaryState(db) {
			return fmt.Errorf("the archive was migrated by a command that only reads")
		}
		return nil
	})

	// --- the model server ---
	sc.Step(`^the model refuses every summarize request with HTTP (\d+)$`, func(code int) error {
		bw.mu.Lock()
		bw.chatCode = code
		bw.mu.Unlock()
		return nil
	})
	sc.Step(`^the model answers every summarize request again$`, func() error {
		bw.mu.Lock()
		bw.chatCode = 0
		bw.mu.Unlock()
		return nil
	})
	sc.Step(`^the model needs (\d+) seconds for every summarize request$`, func(n int) error {
		bw.mu.Lock()
		bw.chatDelay = time.Duration(n) * time.Second
		bw.mu.Unlock()
		return nil
	})
	sc.Step(`^the model server was sent (\d+) (summarize|embed) requests?$`, func(want int, what string) error {
		kind := map[string]string{"summarize": "chat", "embed": "embed"}[what]
		if got := bw.oll.count(kind); got != want {
			return fmt.Errorf("%d %s requests, want %d (%s)", got, what, want, bw.oll.order())
		}
		return nil
	})
	sc.Step(`^the model server was asked to load the model (\d+) times?$`, func(want int) error {
		if got := bw.oll.count("warm"); got != want {
			return fmt.Errorf("%d load requests, want %d (%s)", got, want, bw.oll.order())
		}
		return nil
	})
	sc.Step(`^the model server was asked which models are loaded at most (\d+) times$`, func(max int) error {
		if got := bw.oll.count("ps"); got > max {
			return fmt.Errorf("%d loaded-model checks, want at most %d (%s)", got, max, bw.oll.order())
		}
		return nil
	})
	sc.Step(`^the model server saw the load before the first summarize request$`, func() error { return before("warm", "chat") })
	sc.Step(`^the model server forgets what it was asked$`, func() error {
		bw.oll.reset()
		provider.ResetPrepared()
		return nil
	})
	sc.Step(`^the model server was asked nothing but the model list$`, func() error {
		for _, k := range []string{"ps", "warm", "chat", "embed"} {
			if n := bw.oll.count(k); n != 0 {
				return fmt.Errorf("an empty queue sent %q %d times: %s", k, n, bw.oll.order())
			}
		}
		if n := bw.oll.count("tags"); n > 1 {
			return fmt.Errorf("the model list was read %d times: %s", n, bw.oll.order())
		}
		return nil
	})
	sc.Step(`^the model server is down$`, func() error { bw.oll.Close(); return nil })
	sc.Step(`^the summarizer model is (loaded|cold|not installed)$`, func(s string) error { return setModel("gemma4:e4b", s) })
	sc.Step(`^the embedding model is (loaded|cold|not installed)$`, func(s string) error { return setModel("embeddinggemma:latest", s) })
	sc.Step(`^the embedding model is installed again$`, func() error { return setModel("embeddinggemma:latest", "loaded") })
	sc.Step(`^the summarizer model is cold and needs (\d+) seconds to load$`, func(n int) error {
		bw.oll.loadDelay = time.Duration(n) * time.Second
		return setModel("gemma4:e4b", "cold")
	})

	// --- config and environment ---
	sc.Step(`^the "([^"]+)" preset$`, func(name string) error { usePreset(bw.t, name); return nil })
	sc.Step(`^I set "([^"]+)" in the config$`, func(kv string) error { return checkExit(bw.run("config", "set", kv), 0) })
	sc.Step(`^the config sets warmup\.mode to "([^"]+)"$`, func(v string) error { return checkExit(bw.run("config", "set", "warmup.mode="+v), 0) })
	sc.Step(`^the config sets warmup\.timeout_s to (\d+)$`, func(v int) error {
		return checkExit(bw.run("config", "set", fmt.Sprintf("warmup.timeout_s=%d", v)), 0)
	})
	sc.Step(`^SESSION_INDEX_SUMMARIZE_BUDGET is "([^"]+)"$`, func(v string) error {
		bw.t.Setenv("SESSION_INDEX_SUMMARIZE_BUDGET", v)
		return nil
	})

	// --- time limits ---
	sc.Step(`^the hook starts its detached run$`, func() error { bw.hookEnv(); return nil })
	sc.Step(`^that run is given a summarize budget of "([^"]+)"$`, func(want string) error {
		env := hookBudgetEnv()
		if strings.Join(env, ",") != "SESSION_INDEX_SUMMARIZE_BUDGET="+want {
			return fmt.Errorf("the hook run's environment is %v, want a budget of %s", env, want)
		}
		return nil
	})
	sc.Step(`^that run is given no summarize budget( of its own)?$`, func(string) error {
		if env := hookBudgetEnv(); len(env) != 0 {
			return fmt.Errorf("the hook run's environment is %v, want no budget", env)
		}
		return nil
	})
	sc.Step(`^a summarize run started by hand has a budget of "([^"]+)"$`, func(want string) error {
		if got := manualSummarizeBudget().String(); got != want {
			return fmt.Errorf("manual budget %s, want %s", got, want)
		}
		return nil
	})
	sc.Step(`^the metrics log counts (\d+) failed summarize calls$`, func(want int) error {
		sum, err := bw.metricsSummary()
		if err != nil {
			return err
		}
		if _, failed := summarizeCalls(sum); failed != int64(want) {
			return fmt.Errorf("%d failed summarize calls, want %d (%+v)", failed, want, sum.Models)
		}
		return nil
	})
	sc.Step(`^the metrics log counts (\d+) summarize items and (\d+) failed summarize calls$`, func(items, failed int) error {
		sum, err := bw.metricsSummary()
		if err != nil {
			return err
		}
		var it, fl int64
		for _, m := range sum.Models {
			if m.Stage == metrics.StageSummarize {
				it, fl = it+m.Items, fl+m.Failed
			}
		}
		if it != int64(items) || fl != int64(failed) {
			return fmt.Errorf("%d items and %d failed, want %d and %d (%+v)", it, fl, items, failed, sum.Models)
		}
		return nil
	})
	sc.Step(`^the metrics log counts at least (\d+) embed calls?$`, func(want int) error {
		sum, err := bw.metricsSummary()
		if err != nil {
			return err
		}
		var calls int64
		for _, m := range sum.Models {
			if m.Stage == metrics.StageEmbed {
				calls += m.Calls
			}
		}
		if calls < int64(want) {
			return fmt.Errorf("%d embed calls, want at least %d", calls, want)
		}
		return nil
	})

	// --- the hook and the detached run ---
	sc.Step(`^a transcript to ingest$`, func() error { bw.transcript = filepath.Join(bw.root, "proj", tsid+".jsonl"); return nil })
	sc.Step(`^the hook ingests it( and starts the real embed run| asking for an embed| without asking for an embed)$`, hookIngest)
	sc.Step(`^the detached embed was started (once|twice|(\d+) times)$`, func(word, n string) error {
		want := map[string]int{"once": 1, "twice": 2}[word]
		if word != "once" && word != "twice" {
			fmt.Sscan(n, &want)
		}
		if bw.spawned != want {
			return fmt.Errorf("the detached embed was started %d times, want %d", bw.spawned, want)
		}
		return nil
	})
	sc.Step(`^the detached program prints "([^"]*)"$`, func(s string) error { bw.spawnSays = s; return nil })
	sc.Step(`^the started program is "([^"]+)"$`, func(want string) error {
		if !waitFor(func() bool { return bw.spawnedArgs() != "" }) {
			return fmt.Errorf("the detached program never ran")
		}
		if got := bw.spawnedArgs(); got != want {
			return fmt.Errorf("the program was started with %q, want %q", got, want)
		}
		return nil
	})
	sc.Step(`^the started program saw SESSION_INDEX_SUMMARIZE_BUDGET "([^"]+)"$`, func(want string) error {
		if !waitFor(func() bool { return bw.spawnedBudget() != "" }) {
			return fmt.Errorf("the detached program saw no budget")
		}
		if got := bw.spawnedBudget(); got != want {
			return fmt.Errorf("the program saw budget %q, want %q", got, want)
		}
		return nil
	})
	sc.Step(`^embed\.log contains "([^"]*)"$`, func(want string) error {
		p := filepath.Join(filepath.Dir(dbPath()), "embed.log")
		if !waitFor(func() bool { b, _ := os.ReadFile(p); return strings.Contains(string(b), want) }) {
			b, _ := os.ReadFile(p)
			return fmt.Errorf("embed.log is %q, want it to contain %q", b, want)
		}
		return nil
	})

	// --- embedding ---
	sc.Step(`^every chunk has its vector$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
		if err == nil && n != 0 {
			err = fmt.Errorf("%d chunks have no vector yet", n)
		}
		return err
	})
	sc.Step(`^every chunk is still waiting for its vector$`, func() error {
		all, err := bw.count(`SELECT count(*) FROM chunks`)
		if err != nil {
			return err
		}
		n, err := bw.count(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
		if err == nil && (n != all || all == 0) {
			err = fmt.Errorf("%d of %d chunks are waiting", n, all)
		}
		return err
	})
	sc.Step(`^the summaries have no vectors yet$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL AND kind IN ('summary','filechange')`)
		if err == nil && n == 0 {
			err = fmt.Errorf("every summary chunk already has its vector")
		}
		return err
	})
	sc.Step(`^another summarize run holds the summarize lock$`, func() error {
		st, err := store.OpenReadOnly(dbPath())
		if err != nil {
			return err
		}
		lk, err := summarize.TryLock(st)
		st.Close()
		if err != nil {
			return err
		}
		bw.release = append(bw.release, lk.Release)
		return nil
	})
	sc.Step(`^another embed run holds the embed lock$`, func() error {
		rel, err := holdFileLock(filepath.Join(filepath.Dir(dbPath()), "embed.lock"))
		if err == nil {
			bw.release = append(bw.release, rel)
		}
		return err
	})
	sc.Step(`^another process holds the archive's write lock$`, func() error {
		st, err := store.Open(dbPath())
		if err != nil {
			return err
		}
		tx, err := st.DB().Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('lock-holder','1')`); err != nil {
			return err
		}
		bw.release = append(bw.release, func() { tx.Rollback(); st.Close() })
		return nil
	})

	// --- run records ---
	sc.Step(`^embed\.last holds a UTC timestamp and the words "([^"]*)"$`, func(words string) error {
		when, what, ok := lastEmbedComplaint(dbPath())
		if !ok {
			return fmt.Errorf("there is no embed.last, or it holds no complaint")
		}
		if _, err := time.Parse(time.RFC3339, when); err != nil || !strings.HasSuffix(when, "Z") {
			return fmt.Errorf("embed.last starts with %q, want a UTC timestamp", when)
		}
		if !strings.Contains(what, words) {
			return fmt.Errorf("embed.last says %q, want %q in it", what, words)
		}
		return nil
	})
	sc.Step(`^embed\.last is one line$`, func() error {
		b, err := os.ReadFile(embedLastPath(dbPath()))
		if err == nil && strings.Count(strings.TrimRight(string(b), "\n"), "\n") != 0 {
			err = fmt.Errorf("embed.last holds several lines: %q", b)
		}
		return err
	})
	sc.Step(`^there is no embed\.last$`, func() error {
		if _, err := os.Stat(embedLastPath(dbPath())); err == nil {
			b, _ := os.ReadFile(embedLastPath(dbPath()))
			return fmt.Errorf("embed.last still says %q", b)
		}
		return nil
	})
	sc.Step(`^catchup\.last says the run "([^"]+)" with (\d+) summarized items$`, func(result string, n int) error {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(dbPath()), "catchup.last"))
		if err != nil {
			return err
		}
		f := strings.Split(strings.TrimRight(string(b), "\n"), "\t")
		if len(f) != 7 || f[1] != result || f[5] != fmt.Sprint(n) {
			return fmt.Errorf("catchup.last is %q, want result %s and %d summarized", b, result, n)
		}
		if _, err := time.Parse(time.RFC3339, f[0]); err != nil {
			return fmt.Errorf("catchup.last has no start time: %q", b)
		}
		return nil
	})
	sc.Step(`^catchup\.log has a line for the run$`, func() error {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(dbPath()), "catchup.log"))
		if err == nil && !strings.Contains(string(b), "\tran\t") {
			err = fmt.Errorf("catchup.log is %q", b)
		}
		return err
	})
	utc := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z\b`)
	linesStart := func(text string) error {
		var bad []string
		for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
			if l != "" && !utc.MatchString(l) {
				bad = append(bad, l)
			}
		}
		if len(bad) > 0 || strings.TrimSpace(text) == "" {
			return fmt.Errorf("lines without a UTC timestamp (or no line at all): %q", bad)
		}
		return nil
	}
	sc.Step(`^every line of standard output starts with a UTC timestamp$`, func() error { return linesStart(bw.last.out) })
	sc.Step(`^every line of standard error starts with a UTC timestamp$`, func() error { return linesStart(bw.last.err) })
	sc.Step(`^the run history has an entry for "([^"]+)" with a start, an end, (\d+) summarized items and the stop reason "([^"]+)"$`, func(cmd string, n int, why string) error {
		// Proposed home of the history: runs.jsonl beside the archive, one JSON
		// object per run with command, start, end, summarized and stop.
		b, err := os.ReadFile(filepath.Join(filepath.Dir(dbPath()), "runs.jsonl"))
		if err != nil {
			return fmt.Errorf("there is no run history: %v", err)
		}
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var e struct {
				Command, Start, End, Stop string
				Summarized                int
			}
			if json.Unmarshal([]byte(l), &e) == nil && e.Command == cmd && e.Start != "" && e.End != "" && e.Summarized == n && e.Stop == why {
				return nil
			}
		}
		return fmt.Errorf("no history entry for %s with %d summarized and stop %q in %s", cmd, n, why, b)
	})
	sc.Step(`^the archive no longer lists the transcript as a live file$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM files WHERE path LIKE ? AND deleted_at IS NULL`, "%"+tsid+".jsonl")
		if err == nil && n != 0 {
			err = fmt.Errorf("the files table still lists the deleted transcript as live (%d row)", n)
		}
		return err
	})

	journeySteps(sc) // behaviour_journey_steps_test.go
}

// unq lets a feature write an escaped quote in a step.
func unq(s string) string { return strings.ReplaceAll(s, `\"`, `"`) }

func checkExit(r cliResult, want int) error { return r.exitIs(want) }

// sweepStep archives the session; with embed it also embeds every chunk, then
// forgets what the model server was asked and what the run found ready.
func sweepStep(embed bool) error {
	if err := checkExit(bw.run("sweep"), 0); err != nil {
		return err
	}
	if embed {
		if err := checkExit(bw.run("embed"), 0); err != nil {
			return err
		}
	}
	bw.oll.reset()
	provider.ResetPrepared()
	return nil
}

func summariesHold(n int, status, _, reason string) error {
	q, args := `SELECT count(*) FROM summaries WHERE status = ?`, []any{status}
	if reason != "" {
		q, args = q+` AND fail_reason = ?`, append(args, reason)
	}
	got, err := bw.count(q, args...)
	if err != nil {
		return err
	}
	if got != n {
		return fmt.Errorf("%d %s summary rows (reason %q), want %d", got, status, reason, n)
	}
	return nil
}

func attentionStep(text, cmd string, want bool, more ...string) error {
	ix, err := bw.statusIndex()
	if err != nil {
		return err
	}
	items, _ := ix["attention"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		t := fmt.Sprint(m["text"])
		if !strings.Contains(t, text) {
			continue
		}
		if !want {
			return fmt.Errorf("an attention item mentions %q: %v", text, m)
		}
		for _, s := range more {
			if !strings.Contains(t, s) {
				return fmt.Errorf("the attention item says %q, want %q in it", t, s)
			}
		}
		if cmd != "" && fmt.Sprint(m["command"]) != cmd {
			return fmt.Errorf("the attention item suggests %q, want %q", m["command"], cmd)
		}
		return nil
	}
	if want {
		return fmt.Errorf("no attention item says %q: %v", text, items)
	}
	return nil
}

// setModel puts a model of the fake Ollama in one of three conditions.
func setModel(model, state string) error {
	switch state {
	case "loaded":
		bw.oll.set(model, true, true)
	case "cold":
		bw.oll.set(model, true, false)
	case "not installed":
		bw.oll.set(model, false, false)
	default:
		return fmt.Errorf("unknown model state %q", state)
	}
	return nil
}

// before fails unless the first request of kind a came before the first of kind b.
func before(a, b string) error {
	order := strings.Split(bw.oll.order(), ",")
	ia, ib := -1, -1
	for i, k := range order {
		if k == a && ia < 0 {
			ia = i
		}
		if k == b && ib < 0 {
			ib = i
		}
	}
	if ia < 0 || ib < 0 || ia > ib {
		return fmt.Errorf("%q did not come before %q: %s", a, b, bw.oll.order())
	}
	return nil
}

func summarizeCalls(sum metrics.Summary) (calls, failed int64) {
	for _, m := range sum.Models {
		if m.Stage == metrics.StageSummarize {
			calls, failed = calls+m.Calls, failed+m.Failed
		}
	}
	return
}

// hookEnv exists so that a step reads as an action: the environment is built
// when the step asks for it (hookBudgetEnv).
func (w *behaveWorld) hookEnv() { _ = hookBudgetEnv() }

// hookIngest feeds a transcript to `ingest --stdin-hook` the way the hook does.
func hookIngest(how string) error {
	args := []string{"ingest", "--stdin-hook"}
	real := strings.Contains(how, "real")
	if real || !strings.Contains(how, "without") {
		args = append(args, "--embed")
	}
	if real {
		if err := notWindows(); err != nil {
			return err
		}
		dir, err := os.MkdirTemp("", "bddspawn")
		if err != nil {
			return err
		}
		bw.release = append(bw.release, func() { os.RemoveAll(dir) })
		marker := filepath.Join(dir, "seen.txt")
		fake := filepath.Join(dir, "fake-self")
		script := "#!/bin/sh\n{ echo \"$@\"; echo \"$SESSION_INDEX_SUMMARIZE_BUDGET\"; } > " + marker + ".tmp && mv " + marker + ".tmp " + marker + "\n"
		if bw.spawnSays != "" {
			script += "echo '" + bw.spawnSays + "'\n"
		}
		if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
			return err
		}
		selfPath = func() (string, error) { return fake, nil }
		spawnEmbed = bw.savedSpawn
		bw.spawnedFile = marker
	}
	stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q,"transcript_path":%q}`, tsid, bw.transcript))
	r := bw.run(args...)
	return checkExit(r, 0)
}

// config is imported for the preset names used by feature text.
var _ = config.PresetStandard
