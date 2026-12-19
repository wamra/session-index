// Package pca reduces vectors to a few dimensions with a principal component
// analysis in pure Go. The components are found by randomized subspace
// iteration (a fixed seed and a fixed block layout, so the same input always
// gives the same output), which needs only products with the data matrix and
// never forms the D x D covariance matrix.
package pca

import (
	"errors"
	"math"
	"sort"
	"sync"
)

// Basis is a fitted projection: Project(v)[i] = Comp[i] . (v - Mean).
type Basis struct {
	Dims     int         `json:"dims"`     // input vector size D
	Mean     []float32   `json:"mean"`     // D values
	Comp     [][]float32 `json:"comp"`     // Out unit vectors of D values, strongest first
	Variance []float64   `json:"variance"` // explained variance ratio per component
}

// Out is the number of components.
func (b *Basis) Out() int { return len(b.Comp) }

const (
	iterations = 8
	oversample = 6
	blocks     = 32 // fixed row blocks: the work is split the same way on every machine
)

// Fit computes the first q principal components of the n rows of x (row
// major, n*d values). x is centred in place. It needs n >= 2.
func Fit(x []float32, n, d, q int) (*Basis, error) {
	if n < 2 || d < 1 || len(x) != n*d {
		return nil, errors.New("pca: need at least two rows of equal size")
	}
	q = min(q, d, n-1)
	if q < 1 {
		return nil, errors.New("pca: no components to compute")
	}
	mean := make([]float64, d)
	for r := 0; r < n; r++ {
		row := x[r*d : (r+1)*d]
		for j, v := range row {
			mean[j] += float64(v)
		}
	}
	b := &Basis{Dims: d, Mean: make([]float32, d)}
	for j := range mean {
		mean[j] /= float64(n)
		b.Mean[j] = float32(mean[j])
	}
	// Centre with the float32 mean Project subtracts, so both agree exactly.
	total := 0.0
	parallel(n, func(lo, hi int) float64 {
		s := 0.0
		for r := lo; r < hi; r++ {
			row := x[r*d : (r+1)*d]
			for j := range row {
				row[j] -= b.Mean[j]
				s += float64(row[j]) * float64(row[j])
			}
		}
		return s
	}, func(s float64) { total += s })
	total /= float64(n - 1)
	if total == 0 {
		b.Comp = make([][]float32, q)
		for i := range b.Comp {
			b.Comp[i] = make([]float32, d)
			b.Comp[i][min(i, d-1)] = 1
		}
		b.Variance = make([]float64, q)
		return b, nil
	}

	p := min(q+oversample, d, n-1)
	v := make([][]float64, p) // p vectors of D values
	seed := uint64(0x9E3779B97F4A7C15)
	for i := range v {
		v[i] = make([]float64, d)
		for j := range v[i] {
			seed ^= seed << 13
			seed ^= seed >> 7
			seed ^= seed << 17
			v[i][j] = float64(seed>>11)/float64(1<<53)*2 - 1
		}
	}
	orthonormalize(v)
	t := make([]float64, n*p)
	for it := 0; it < iterations; it++ {
		project(x, n, d, v, t)
		w := backProject(x, n, d, p, t)
		orthonormalize(w)
		v = w
	}
	project(x, n, d, v, t)
	// B = T^T T / (n-1), the covariance inside the subspace.
	bm := make([][]float64, p)
	for i := range bm {
		bm[i] = make([]float64, p)
	}
	for r := 0; r < n; r++ {
		row := t[r*p : (r+1)*p]
		for i := 0; i < p; i++ {
			for j := i; j < p; j++ {
				bm[i][j] += row[i] * row[j]
			}
		}
	}
	for i := 0; i < p; i++ {
		for j := i; j < p; j++ {
			bm[i][j] /= float64(n - 1)
			bm[j][i] = bm[i][j]
		}
	}
	vals, vecs := jacobi(bm)
	order := make([]int, p)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, c int) bool { return vals[order[a]] > vals[order[c]] })
	b.Comp = make([][]float32, q)
	b.Variance = make([]float64, q)
	for i := 0; i < q; i++ {
		k := order[i]
		comp := make([]float64, d)
		for j := 0; j < p; j++ {
			c := vecs[j][k]
			for e := range comp {
				comp[e] += c * v[j][e]
			}
		}
		// Sign convention: the largest entry is positive.
		big := 0
		for e := range comp {
			if math.Abs(comp[e]) > math.Abs(comp[big]) {
				big = e
			}
		}
		if comp[big] < 0 {
			for e := range comp {
				comp[e] = -comp[e]
			}
		}
		b.Comp[i] = make([]float32, d)
		for e := range comp {
			b.Comp[i][e] = float32(comp[e])
		}
		b.Variance[i] = vals[k] / total
	}
	return b, nil
}

// Project writes the coordinates of v (D values) into out (Out values).
func (b *Basis) Project(v []float32, out []float64) {
	for i, c := range b.Comp {
		s := 0.0
		for j, cv := range c {
			s += float64(cv) * float64(v[j]-b.Mean[j])
		}
		out[i] = s
	}
}

// parallel runs f over [0,n) split in the fixed block layout and feeds the
// per-block results to sum in block order.
func parallel(n int, f func(lo, hi int) float64, sum func(float64)) {
	res := make([]float64, blocks)
	var wg sync.WaitGroup
	for b := 0; b < blocks; b++ {
		lo, hi := n*b/blocks, n*(b+1)/blocks
		if lo == hi {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[b] = f(lo, hi)
		}()
	}
	wg.Wait()
	for _, r := range res {
		sum(r)
	}
}

// project sets t[r][i] = x[r] . v[i].
func project(x []float32, n, d int, v [][]float64, t []float64) {
	p := len(v)
	parallel(n, func(lo, hi int) float64 {
		for r := lo; r < hi; r++ {
			row := x[r*d : (r+1)*d]
			for i := 0; i < p; i++ {
				s := 0.0
				vi := v[i]
				for j, xv := range row {
					s += float64(xv) * vi[j]
				}
				t[r*p+i] = s
			}
		}
		return 0
	}, func(float64) {})
}

// backProject returns w[i] = sum_r t[r][i] * x[r].
func backProject(x []float32, n, d, p int, t []float64) [][]float64 {
	part := make([][]float64, blocks)
	var wg sync.WaitGroup
	for b := 0; b < blocks; b++ {
		lo, hi := n*b/blocks, n*(b+1)/blocks
		if lo == hi {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			acc := make([]float64, p*d)
			for r := lo; r < hi; r++ {
				row := x[r*d : (r+1)*d]
				for i := 0; i < p; i++ {
					c := t[r*p+i]
					a := acc[i*d : (i+1)*d]
					for j, xv := range row {
						a[j] += c * float64(xv)
					}
				}
			}
			part[b] = acc
		}()
	}
	wg.Wait()
	w := make([][]float64, p)
	for i := range w {
		w[i] = make([]float64, d)
		for _, acc := range part {
			if acc == nil {
				continue
			}
			a := acc[i*d : (i+1)*d]
			for j := range a {
				w[i][j] += a[j]
			}
		}
	}
	return w
}

// orthonormalize applies modified Gram-Schmidt in place. A vector that
// collapses to zero is replaced by a unit axis not yet used.
func orthonormalize(v [][]float64) {
	for i := range v {
		for pass := 0; pass < 2; pass++ {
			for k := 0; k < i; k++ {
				dot := 0.0
				for j := range v[i] {
					dot += v[i][j] * v[k][j]
				}
				for j := range v[i] {
					v[i][j] -= dot * v[k][j]
				}
			}
		}
		norm := 0.0
		for _, e := range v[i] {
			norm += e * e
		}
		norm = math.Sqrt(norm)
		if norm < 1e-12 {
			for j := range v[i] {
				v[i][j] = 0
			}
			v[i][i%len(v[i])] = 1
			continue
		}
		for j := range v[i] {
			v[i][j] /= norm
		}
	}
}

// jacobi returns the eigenvalues and eigenvectors (column k of vecs) of the
// small symmetric matrix a.
func jacobi(a [][]float64) (vals []float64, vecs [][]float64) {
	n := len(a)
	m := make([][]float64, n)
	vecs = make([][]float64, n)
	for i := range a {
		m[i] = append([]float64(nil), a[i]...)
		vecs[i] = make([]float64, n)
		vecs[i][i] = 1
	}
	for sweep := 0; sweep < 60; sweep++ {
		off := 0.0
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				off += m[i][j] * m[i][j]
			}
		}
		if off < 1e-24 {
			break
		}
		for pI := 0; pI < n; pI++ {
			for qI := pI + 1; qI < n; qI++ {
				if math.Abs(m[pI][qI]) < 1e-300 {
					continue
				}
				theta := (m[qI][qI] - m[pI][pI]) / (2 * m[pI][qI])
				t := 1 / (math.Abs(theta) + math.Sqrt(theta*theta+1))
				if theta < 0 {
					t = -t
				}
				c := 1 / math.Sqrt(t*t+1)
				s := t * c
				for k := 0; k < n; k++ {
					mkp, mkq := m[k][pI], m[k][qI]
					m[k][pI], m[k][qI] = c*mkp-s*mkq, s*mkp+c*mkq
				}
				for k := 0; k < n; k++ {
					mpk, mqk := m[pI][k], m[qI][k]
					m[pI][k], m[qI][k] = c*mpk-s*mqk, s*mpk+c*mqk
				}
				for k := 0; k < n; k++ {
					vkp, vkq := vecs[k][pI], vecs[k][qI]
					vecs[k][pI], vecs[k][qI] = c*vkp-s*vkq, s*vkp+c*vkq
				}
			}
		}
	}
	vals = make([]float64, n)
	for i := range vals {
		vals[i] = m[i][i]
	}
	return vals, vecs
}

// ProjectCentered is Project for a row that already has Mean subtracted (the
// rows Fit centres in place).
func (b *Basis) ProjectCentered(v []float32, out []float64) {
	for i, c := range b.Comp {
		s := 0.0
		for j, cv := range c {
			s += float64(cv) * float64(v[j])
		}
		out[i] = s
	}
}
