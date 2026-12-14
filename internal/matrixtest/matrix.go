// Package matrixtest runs one test body over the combinations of a set of
// named conditions, so that a scenario matrix is declared once, in code, and
// the combinations, their names and their count all derive from it.
//
// A matrix names its dimensions and the levels of each, says whether every
// combination runs (Full) or the smallest set found that still puts every
// pair of levels together at least once (Pairwise), and lists the
// combinations that cannot occur, each with its reason. Run starts one subtest
// per combination, named "combo:dim=level,dim=level", which is what the
// coverage report counts.
//
// The package is the same file in every repository that uses it; it depends
// on the standard library alone.
package matrixtest

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Strategy says which combinations of a matrix run.
type Strategy int

const (
	// Full runs every combination that no exclusion removes.
	Full Strategy = iota
	// Pairwise runs a subset in which every pair of levels of two different
	// dimensions that can occur together does occur together at least once.
	Pairwise
)

func (s Strategy) String() string {
	if s == Pairwise {
		return "pairwise"
	}
	return "full factorial"
}

// Dim is one condition and the values it takes.
type Dim struct {
	Name   string
	Levels []string
}

// Combo is one combination: the level chosen for each dimension.
type Combo struct {
	dims   []string
	levels map[string]string
}

// Get returns the level of the named dimension. It panics on a name the
// matrix does not have, because that is a mistake in the test, not a result.
func (c Combo) Get(dim string) string {
	v, ok := c.levels[dim]
	if !ok {
		panic("matrixtest: no dimension named " + dim)
	}
	return v
}

// Is reports whether the named dimension has the given level.
func (c Combo) Is(dim, level string) bool { return c.Get(dim) == level }

// String lists the levels in the order the matrix declares its dimensions.
func (c Combo) String() string {
	parts := make([]string, len(c.dims))
	for i, d := range c.dims {
		parts[i] = d + "=" + c.levels[d]
	}
	return strings.Join(parts, ",")
}

// Exclusion removes the combinations that Match accepts. Reason says why they
// cannot occur; it is written to the matrix document.
type Exclusion struct {
	Reason string
	Match  func(Combo) bool
}

// Matrix is a set of conditions to combine.
type Matrix struct {
	Name     string
	Dims     []Dim
	Strategy Strategy
	Exclude  []Exclusion
}

// check reports a matrix that cannot be combined.
func (m Matrix) check() error {
	if m.Name == "" {
		return fmt.Errorf("matrixtest: a matrix needs a name")
	}
	if len(m.Dims) == 0 {
		return fmt.Errorf("matrixtest: matrix %s has no dimensions", m.Name)
	}
	seen := map[string]bool{}
	for _, d := range m.Dims {
		if d.Name == "" || seen[d.Name] {
			return fmt.Errorf("matrixtest: matrix %s: dimension name %q is empty or repeated", m.Name, d.Name)
		}
		seen[d.Name] = true
		if len(d.Levels) == 0 {
			return fmt.Errorf("matrixtest: matrix %s: dimension %s has no levels", m.Name, d.Name)
		}
		lv := map[string]bool{}
		for _, l := range d.Levels {
			if lv[l] {
				return fmt.Errorf("matrixtest: matrix %s: dimension %s repeats level %q", m.Name, d.Name, l)
			}
			lv[l] = true
		}
	}
	for _, e := range m.Exclude {
		if e.Reason == "" || e.Match == nil {
			return fmt.Errorf("matrixtest: matrix %s: an exclusion needs a reason and a match", m.Name)
		}
	}
	return nil
}

// all returns every combination, in declaration order, and how many of them
// each exclusion removed (a combination counts for the first that matches).
func (m Matrix) all() (valid []Combo, removed []int) {
	names := make([]string, len(m.Dims))
	for i, d := range m.Dims {
		names[i] = d.Name
	}
	removed = make([]int, len(m.Exclude))
	idx := make([]int, len(m.Dims))
	for {
		c := Combo{dims: names, levels: make(map[string]string, len(names))}
		for i, d := range m.Dims {
			c.levels[d.Name] = d.Levels[idx[i]]
		}
		excluded := false
		for i, e := range m.Exclude {
			if e.Match(c) {
				removed[i]++
				excluded = true
				break
			}
		}
		if !excluded {
			valid = append(valid, c)
		}
		i := len(idx) - 1
		for ; i >= 0; i-- {
			idx[i]++
			if idx[i] < len(m.Dims[i].Levels) {
				break
			}
			idx[i] = 0
		}
		if i < 0 {
			return valid, removed
		}
	}
}

// pairs returns the level pairs of two different dimensions that c holds.
func pairs(c Combo) []string {
	var out []string
	for i := 0; i < len(c.dims); i++ {
		for j := i + 1; j < len(c.dims); j++ {
			a, b := c.dims[i], c.dims[j]
			out = append(out, a+"="+c.levels[a]+"&"+b+"="+c.levels[b])
		}
	}
	return out
}

// Combos returns the combinations the matrix runs, in a fixed order.
func (m Matrix) Combos() ([]Combo, error) {
	if err := m.check(); err != nil {
		return nil, err
	}
	valid, _ := m.all()
	if len(valid) == 0 {
		return nil, fmt.Errorf("matrixtest: matrix %s: the exclusions leave no combination", m.Name)
	}
	if m.Strategy == Full || len(m.Dims) < 2 {
		return valid, nil
	}
	// Pairwise: take, again and again, the combination that covers the most
	// pairs not yet covered; the first one wins a tie, so the result is fixed.
	open := map[string]bool{}
	for _, c := range valid {
		for _, p := range pairs(c) {
			open[p] = true
		}
	}
	var chosen []Combo
	used := make([]bool, len(valid))
	for len(open) > 0 {
		best, bestGain := -1, 0
		for i, c := range valid {
			if used[i] {
				continue
			}
			gain := 0
			for _, p := range pairs(c) {
				if open[p] {
					gain++
				}
			}
			if gain > bestGain {
				best, bestGain = i, gain
			}
		}
		used[best] = true
		chosen = append(chosen, valid[best])
		for _, p := range pairs(valid[best]) {
			delete(open, p)
		}
	}
	return chosen, nil
}

// Run starts one subtest per combination, named "combo:" and the combination.
// With MATRIX_DOC_DIR set it also writes the matrix document there.
func Run(t *testing.T, m Matrix, body func(t *testing.T, c Combo)) {
	t.Helper()
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("MATRIX_DOC_DIR"); dir != "" {
		if err := m.writeDoc(dir, t.Name(), combos); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range combos {
		t.Run("combo:"+c.String(), func(t *testing.T) { body(t, c) })
	}
}

// Markdown describes the matrix: its dimensions, its strategy, what is
// excluded and why, and the combinations that run.
func (m Matrix) Markdown(test string, combos []Combo) string {
	valid, removed := m.all()
	total := 1
	for _, d := range m.Dims {
		total *= len(d.Levels)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n\n", m.Name)
	fmt.Fprintf(&b, "Test: `%s`. Strategy: %s. Combinations run: %d of %d possible (%d after exclusions).\n\n",
		test, m.Strategy, len(combos), total, len(valid))
	b.WriteString("| Dimension | Levels |\n|---|---|\n")
	for _, d := range m.Dims {
		fmt.Fprintf(&b, "| %s | %s |\n", d.Name, strings.Join(d.Levels, ", "))
	}
	if len(m.Exclude) > 0 {
		b.WriteString("\n| Excluded | Combinations removed |\n|---|---|\n")
		for i, e := range m.Exclude {
			fmt.Fprintf(&b, "| %s | %d |\n", e.Reason, removed[i])
		}
	}
	b.WriteString("\nCombinations:\n\n")
	for _, c := range combos {
		fmt.Fprintf(&b, "- %s\n", c)
	}
	return b.String()
}

func (m Matrix) writeDoc(dir, test string, combos []Combo) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '_'
	}, test+"__"+m.Name)
	return os.WriteFile(filepath.Join(dir, name+".md"), []byte(m.Markdown(test, combos)), 0o644)
}

// Uncovered returns the pairs of levels that can occur together in the
// matrix and that no combination in combos holds; it is empty for the result
// of Combos. Tests of a matrix use it to show what a hand-picked list misses.
func (m Matrix) Uncovered(combos []Combo) []string {
	valid, _ := m.all()
	open := map[string]bool{}
	for _, c := range valid {
		for _, p := range pairs(c) {
			open[p] = true
		}
	}
	for _, c := range combos {
		for _, p := range pairs(c) {
			delete(open, p)
		}
	}
	out := make([]string, 0, len(open))
	for p := range open {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
