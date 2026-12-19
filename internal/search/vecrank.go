package search

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/binary"
	"math"
	"sort"

	"github.com/wamra/session-index/internal/store"
)

// rankVectors reads the chunk_vec rows f selects in one read transaction and
// returns the n nearest to v by Euclidean (L2) distance, nearest first, as
// candidates scored 1 - distance (the score the vec0 KNN gave). n <= 0
// returns every row. Rows of another size are skipped. The ranking is exact:
// every selected vector is compared, as vec0 did.
func rankVectors(ctx context.Context, db *sql.DB, v []float32, n int, f store.VecFilter) ([]cand, error) {
	out, _, err := rankVectorsN(ctx, db, v, n, f)
	return out, err
}

// rankVectorsN is rankVectors that also reports how many vectors it compared.
func rankVectorsN(ctx context.Context, db *sql.DB, v []float32, n int, f store.VecFilter) ([]cand, int, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	h := &candHeap{}
	scanned := 0
	err = store.ScanVectors(ctx, tx, f, func(r *store.VecRow) error {
		if len(r.Embedding) != 4*len(v) {
			return nil
		}
		scanned++
		d := l2sq(r.Embedding, v)
		switch {
		case n <= 0 || h.Len() < n:
			heap.Push(h, scored{r.ID, d})
		case d < (*h)[0].d:
			(*h)[0] = scored{r.ID, d}
			heap.Fix(h, 0)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	items := *h
	sort.Slice(items, func(i, j int) bool {
		if items[i].d != items[j].d {
			return items[i].d < items[j].d
		}
		return items[i].id < items[j].id
	})
	out := make([]cand, len(items))
	for i, it := range items {
		out[i] = cand{id: it.id, score: 1 - math.Sqrt(it.d)}
	}
	return out, scanned, nil
}

// l2sq is the squared L2 distance between the little-endian float32 vector b
// and v (len(b) == 4*len(v)), summed in float32 lanes like sqlite-vec.
func l2sq(b []byte, v []float32) float64 {
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+3 < len(v); i += 4 {
		x0 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])) - v[i]
		x1 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+4:])) - v[i+1]
		x2 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+8:])) - v[i+2]
		x3 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+12:])) - v[i+3]
		s0 += x0 * x0
		s1 += x1 * x1
		s2 += x2 * x2
		s3 += x3 * x3
	}
	for ; i < len(v); i++ {
		x := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])) - v[i]
		s0 += x * x
	}
	return float64((s0 + s1) + (s2 + s3))
}

type scored struct {
	id int64
	d  float64
}

// candHeap is a max-heap on distance: the root is the worst kept candidate.
type candHeap []scored

func (h candHeap) Len() int           { return len(h) }
func (h candHeap) Less(i, j int) bool { return h[i].d > h[j].d }
func (h candHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *candHeap) Push(x any)        { *h = append(*h, x.(scored)) }
func (h *candHeap) Pop() any {
	o := *h
	x := o[len(o)-1]
	*h = o[:len(o)-1]
	return x
}
