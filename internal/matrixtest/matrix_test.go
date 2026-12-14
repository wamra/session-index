package matrixtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func three() Matrix {
	return Matrix{
		Name: "three",
		Dims: []Dim{
			{"mode", []string{"rw", "ro"}},
			{"index", []string{"absent", "empty", "full"}},
			{"peers", []string{"on", "off"}},
		},
	}
}

func TestFullRunsEveryCombination(t *testing.T) {
	m := three()
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	if len(combos) != 12 {
		t.Fatalf("got %d combinations, want 12", len(combos))
	}
	if got, want := combos[0].String(), "mode=rw,index=absent,peers=on"; got != want {
		t.Errorf("first combination %q, want %q", got, want)
	}
	if got, want := combos[11].String(), "mode=ro,index=full,peers=off"; got != want {
		t.Errorf("last combination %q, want %q", got, want)
	}
	seen := map[string]bool{}
	for _, c := range combos {
		seen[c.String()] = true
	}
	if len(seen) != 12 {
		t.Errorf("%d distinct combinations, want 12", len(seen))
	}
}

func TestExclusionRemovesAndCounts(t *testing.T) {
	m := three()
	m.Exclude = []Exclusion{
		{"a read-only open of an index that does not exist fails before peers are read",
			func(c Combo) bool { return c.Is("mode", "ro") && c.Is("index", "absent") }},
		{"never matches", func(c Combo) bool { return false }},
	}
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	if len(combos) != 10 {
		t.Fatalf("got %d combinations, want 10", len(combos))
	}
	for _, c := range combos {
		if c.Get("mode") == "ro" && c.Get("index") == "absent" {
			t.Errorf("excluded combination ran: %s", c)
		}
	}
	doc := m.Markdown("TestX", combos)
	for _, want := range []string{
		"### three",
		"Strategy: full factorial. Combinations run: 10 of 12 possible (10 after exclusions).",
		"| index | absent, empty, full |",
		"| a read-only open of an index that does not exist fails before peers are read | 2 |",
		"| never matches | 0 |",
		"- mode=rw,index=absent,peers=on\n",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document lacks %q:\n%s", want, doc)
		}
	}
}

func TestPairwiseCoversEveryPairWithFewerCombinations(t *testing.T) {
	m := Matrix{
		Name:     "four",
		Strategy: Pairwise,
		Dims: []Dim{
			{"a", []string{"1", "2", "3"}},
			{"b", []string{"1", "2", "3"}},
			{"c", []string{"1", "2", "3"}},
			{"d", []string{"1", "2", "3"}},
		},
	}
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	if len(combos) >= 81 || len(combos) < 9 {
		t.Fatalf("pairwise chose %d combinations; want at least 9 and far fewer than 81", len(combos))
	}
	if len(combos) > 15 {
		t.Errorf("pairwise chose %d combinations for four dimensions of three levels; the greedy pick should need at most 15", len(combos))
	}
	if miss := m.Uncovered(combos); len(miss) != 0 {
		t.Errorf("pairs not covered: %v", miss)
	}
	again, _ := m.Combos()
	for i := range combos {
		if combos[i].String() != again[i].String() {
			t.Fatalf("the choice is not stable: %s then %s", combos[i], again[i])
		}
	}
	if miss := m.Uncovered(combos[:len(combos)-1]); len(miss) == 0 {
		t.Errorf("dropping the last combination loses no pair, so it was not needed")
	}
}

func TestPairwiseLeavesOutPairsThatCannotOccur(t *testing.T) {
	m := three()
	m.Strategy = Pairwise
	m.Exclude = []Exclusion{{"no peers without an index",
		func(c Combo) bool { return c.Is("index", "absent") && c.Is("peers", "on") }}}
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range combos {
		if c.Is("index", "absent") && c.Is("peers", "on") {
			t.Errorf("excluded combination chosen: %s", c)
		}
	}
	if miss := m.Uncovered(combos); len(miss) != 0 {
		t.Errorf("pairs not covered: %v", miss)
	}
	if len(combos) >= 10 {
		t.Errorf("pairwise chose %d of the 10 valid combinations", len(combos))
	}
	if miss := m.Uncovered(nil); len(miss) != 15 {
		t.Errorf("%d pairs can occur, want 15 (16 less the excluded one): %v", len(miss), miss)
	}
}

func TestPairwiseOfOneDimensionIsItsLevels(t *testing.T) {
	m := Matrix{Name: "one", Strategy: Pairwise, Dims: []Dim{{"os", []string{"mac", "linux", "windows"}}}}
	combos, err := m.Combos()
	if err != nil {
		t.Fatal(err)
	}
	if len(combos) != 3 {
		t.Errorf("got %d, want 3", len(combos))
	}
}

func TestBadMatrixIsRefused(t *testing.T) {
	yes := func(Combo) bool { return true }
	cases := map[string]Matrix{
		"needs a name":         {Dims: []Dim{{"a", []string{"1"}}}},
		"has no dimensions":    {Name: "m"},
		"empty or repeated":    {Name: "m", Dims: []Dim{{"a", []string{"1"}}, {"a", []string{"2"}}}},
		`name "" is empty`:     {Name: "m", Dims: []Dim{{"", []string{"1"}}}},
		"has no levels":        {Name: "m", Dims: []Dim{{"a", nil}}},
		`repeats level "1"`:    {Name: "m", Dims: []Dim{{"a", []string{"1", "1"}}}},
		"needs a reason":       {Name: "m", Dims: []Dim{{"a", []string{"1"}}}, Exclude: []Exclusion{{"", yes}}},
		"a reason and a match": {Name: "m", Dims: []Dim{{"a", []string{"1"}}}, Exclude: []Exclusion{{"why", nil}}},
		"leave no combination": {Name: "m", Dims: []Dim{{"a", []string{"1"}}}, Exclude: []Exclusion{{"all", yes}}},
	}
	for want, m := range cases {
		_, err := m.Combos()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

func TestComboAccessors(t *testing.T) {
	combos, _ := three().Combos()
	c := combos[0]
	if !c.Is("mode", "rw") || c.Is("mode", "ro") {
		t.Errorf("Is disagrees with %s", c)
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "no dimension named plaform") {
			t.Errorf("a misspelt dimension must panic with its name, got %v", r)
		}
	}()
	c.Get("plaform")
}

func TestStrategyNames(t *testing.T) {
	if Full.String() != "full factorial" || Pairwise.String() != "pairwise" {
		t.Errorf("got %q and %q", Full, Pairwise)
	}
}

func TestRunNamesOneSubtestPerCombinationAndWritesTheDocument(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "doc")
	t.Setenv("MATRIX_DOC_DIR", dir)
	var ran []string
	Run(t, three(), func(t *testing.T, c Combo) {
		if want := "/combo:" + c.String(); !strings.HasSuffix(t.Name(), want) {
			t.Errorf("subtest %q does not end in %q", t.Name(), want)
		}
		ran = append(ran, c.String())
	})
	if len(ran) != 12 {
		t.Fatalf("ran %d combinations, want 12", len(ran))
	}
	body, err := os.ReadFile(filepath.Join(dir, "TestRunNamesOneSubtestPerCombinationAndWritesTheDocument__three.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "Test: `TestRunNamesOneSubtestPerCombinationAndWritesTheDocument`.") ||
		strings.Count(string(body), "\n- mode=") != 12 {
		t.Errorf("unexpected document:\n%s", body)
	}
}

func TestRunWithoutDocDirWritesNothing(t *testing.T) {
	t.Setenv("MATRIX_DOC_DIR", "")
	n := 0
	Run(t, three(), func(t *testing.T, c Combo) { n++ })
	if n != 12 {
		t.Errorf("ran %d, want 12", n)
	}
}

func TestDocNameKeepsToSafeCharacters(t *testing.T) {
	dir := t.TempDir()
	m := three()
	m.Name = "peer search / read-only"
	combos, _ := m.Combos()
	if err := m.writeDoc(dir, "TestA/sub", combos); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "TestA_sub__peer_search___read-only.md")); err != nil {
		t.Error(err)
	}
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.writeDoc(filepath.Join(blocked, "under"), "T", combos); err == nil {
		t.Error("writing under a file must fail")
	}
}
