// Package bddtest keeps the behaviour scenarios honest. Every scenario of the
// directories named features_behaviour carries one id tag (@S-<AREA>-<nn>), and
// a scenario for behaviour that does not exist yet also carries @gap.
//
// A suite installs Runner on its godog scenario context. The runner records
// which ids ran and skips the @gap scenarios, saying why, unless
// BDD_RUN_GAPS=1 is set: then they run, and fail until the behaviour exists.
// Scan reads the feature files as text, so the ids can be checked without a
// Gherkin parser; the traceability test in this package does that for every
// features_behaviour directory of the repository.
//
// The package is test support: nothing but tests imports it.
package bddtest

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// DirName is the name of the directory that holds the behaviour scenarios of a package.
const DirName = "features_behaviour"

var idPattern = regexp.MustCompile(`^@S-[A-Z]{3}-\d{2}$`)

// Scenario is one scenario (or outline) of a feature file.
type Scenario struct {
	ID   string
	Name string
	File string
	Line int
	Gap  bool
}

// Scan lists the scenarios of the .feature files in dir and the problems with
// their tags: a scenario without an id, with two, or with a malformed one.
func Scan(dir string) (list []Scenario, problems []string, err error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.feature"))
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(files)
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return nil, nil, err
		}
		sc := bufio.NewScanner(fh)
		var tags []string
		n := 0
		for sc.Scan() {
			n++
			line := strings.TrimSpace(sc.Text())
			switch {
			case strings.HasPrefix(line, "@"):
				tags = append(tags, strings.Fields(line)...)
			case strings.HasPrefix(line, "Feature:"):
				tags = nil
			case strings.HasPrefix(line, "Scenario:"), strings.HasPrefix(line, "Scenario Outline:"):
				s := Scenario{File: f, Line: n, Name: strings.TrimSpace(line[strings.Index(line, ":")+1:])}
				var ids []string
				for _, t := range tags {
					switch {
					case t == "@gap":
						s.Gap = true
					case strings.HasPrefix(t, "@S-"):
						ids = append(ids, t)
					}
				}
				where := fmt.Sprintf("%s:%d (%s)", f, n, s.Name)
				switch {
				case len(ids) == 0:
					problems = append(problems, where+": no id tag")
				case len(ids) > 1:
					problems = append(problems, where+": more than one id tag "+strings.Join(ids, " "))
				case !idPattern.MatchString(ids[0]):
					problems = append(problems, where+": malformed id "+ids[0])
				default:
					s.ID = strings.TrimPrefix(ids[0], "@")
				}
				list = append(list, s)
				tags = nil
			}
		}
		fh.Close()
		if err := sc.Err(); err != nil {
			return nil, nil, err
		}
	}
	return list, problems, nil
}

// Runner records which scenarios ran and skips the ones that are gaps.
type Runner struct {
	mu  sync.Mutex
	ran map[string]int
}

// NewRunner returns a runner with nothing run yet.
func NewRunner() *Runner { return &Runner{ran: map[string]int{}} }

// Install adds the runner's hook to a suite's scenario context.
func (r *Runner) Install(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, s *godog.Scenario) (context.Context, error) {
		id, gap := "", false
		for _, t := range s.Tags {
			switch {
			case t.Name == "@gap":
				gap = true
			case strings.HasPrefix(t.Name, "@S-"):
				id = strings.TrimPrefix(t.Name, "@")
			}
		}
		r.mu.Lock()
		r.ran[id]++
		r.mu.Unlock()
		if gap && os.Getenv("BDD_RUN_GAPS") == "" {
			reason, ok := Gaps[id]
			if !ok {
				reason = "no reason registered"
			}
			if t := godog.T(ctx); t != nil {
				t.Logf("GAP %s skipped: %s", id, reason)
			}
			return ctx, godog.ErrSkip
		}
		return ctx, nil
	})
}

// Check fails the test unless every scenario of dir ran, no id is used twice
// and every scenario has one id. It logs the counts and the gaps.
func (r *Runner) Check(t *testing.T, dir string) {
	t.Helper()
	list, problems, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	seen := map[string]bool{}
	gaps := 0
	for _, s := range list {
		if s.ID == "" {
			continue
		}
		if seen[s.ID] {
			t.Errorf("%s: id %s is used twice", s.File, s.ID)
		}
		seen[s.ID] = true
		r.mu.Lock()
		n := r.ran[s.ID]
		r.mu.Unlock()
		if n == 0 {
			t.Errorf("%s:%d: scenario %s never ran", s.File, s.Line, s.ID)
		}
		if s.Gap {
			gaps++
			t.Logf("gap %s: %s", s.ID, Gaps[s.ID])
		}
	}
	t.Logf("%s: %d scenarios, %d gaps", dir, len(list), gaps)
}
