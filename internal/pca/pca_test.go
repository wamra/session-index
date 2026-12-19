package pca

import (
	"math"
	"testing"
)

// synth builds n rows in d dimensions whose variance sits on three known
// axes (std 10, 4, 1) plus a small isotropic noise, around a fixed offset.
func synth(n, d int) []float32 {
	x := make([]float32, n*d)
	seed := uint64(12345)
	rnd := func() float64 {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		return float64(seed>>11)/float64(1<<53)*2 - 1
	}
	for r := 0; r < n; r++ {
		row := x[r*d : (r+1)*d]
		for j := range row {
			row[j] = float32(5 + 0.05*rnd())
		}
		row[3] += float32(10 * math.Sqrt(3) * rnd())
		row[7] += float32(4 * math.Sqrt(3) * rnd())
		row[11] += float32(1 * math.Sqrt(3) * rnd())
	}
	return x
}

func TestFitFindsTheStrongAxes(t *testing.T) {
	const n, d = 4000, 24
	x := synth(n, d)
	orig := append([]float32(nil), x...)
	b, err := Fit(x, n, d, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i, axis := range []int{3, 7, 11} {
		if got := math.Abs(float64(b.Comp[i][axis])); got < 0.99 {
			t.Errorf("component %d: weight %.3f on axis %d, want ~1", i, got, axis)
		}
		if b.Comp[i][axis] < 0 {
			t.Errorf("component %d: sign convention broken", i)
		}
	}
	// Variance ratios: 100 : 16 : 1 of the total (about 117 plus noise).
	if b.Variance[0] < 0.8 || b.Variance[0] > 0.9 || b.Variance[1] < 0.1 || b.Variance[1] > 0.17 || b.Variance[2] > 0.02 {
		t.Errorf("variance %v", b.Variance)
	}
	// Components are orthonormal.
	for i := range b.Comp {
		for k := i; k < len(b.Comp); k++ {
			dot := 0.0
			for j := range b.Comp[i] {
				dot += float64(b.Comp[i][j]) * float64(b.Comp[k][j])
			}
			want := 0.0
			if i == k {
				want = 1
			}
			if math.Abs(dot-want) > 1e-4 {
				t.Errorf("comp %d . comp %d = %v", i, k, dot)
			}
		}
	}
	// Project reproduces the coordinates of a training row, and the
	// coordinate spread of the first axis matches its standard deviation (10).
	out := make([]float64, 3)
	var s, s2 float64
	for r := 0; r < n; r++ {
		b.Project(orig[r*d:(r+1)*d], out)
		s += out[0]
		s2 += out[0] * out[0]
	}
	if mean := s / n; math.Abs(mean) > 0.5 {
		t.Errorf("projected mean %v", mean)
	}
	if sd := math.Sqrt(s2 / n); sd < 9.3 || sd > 10.7 {
		t.Errorf("projected sd %v, want ~10", sd)
	}
}

func TestFitIsDeterministic(t *testing.T) {
	const n, d = 1500, 16
	a, _ := Fit(synth(n, d), n, d, 2)
	b, _ := Fit(synth(n, d), n, d, 2)
	for i := range a.Comp {
		for j := range a.Comp[i] {
			if a.Comp[i][j] != b.Comp[i][j] {
				t.Fatalf("component %d differs at %d", i, j)
			}
		}
		if a.Variance[i] != b.Variance[i] {
			t.Fatal("variance differs")
		}
	}
}

func TestFitEdgeCases(t *testing.T) {
	if _, err := Fit([]float32{1, 2}, 1, 2, 2); err == nil {
		t.Error("one row accepted")
	}
	// Identical rows: no variance, still a valid (unit) basis.
	x := []float32{1, 2, 3, 1, 2, 3, 1, 2, 3}
	b, err := Fit(x, 3, 3, 2)
	if err != nil || len(b.Comp) != 2 || b.Variance[0] != 0 {
		t.Fatalf("constant data: %v %+v", err, b)
	}
	// More components than rows allow are clamped.
	b, err = Fit([]float32{0, 0, 1, 1, 5, 7}, 3, 2, 9)
	if err != nil || b.Out() != 2 {
		t.Fatalf("clamp: %v %+v", err, b)
	}
}

func TestProjectCenteredAgreesWithProject(t *testing.T) {
	const n, d = 300, 12
	x := synth(n, d)
	orig := append([]float32(nil), x...)
	b, _ := Fit(x, n, d, 2)
	a, c := make([]float64, 2), make([]float64, 2)
	for r := 0; r < n; r++ {
		b.Project(orig[r*d:(r+1)*d], a)
		b.ProjectCentered(x[r*d:(r+1)*d], c)
		if a[0] != c[0] || a[1] != c[1] {
			t.Fatalf("row %d: %v vs %v", r, a, c)
		}
	}
}
