// Package vecmap exports a sample of the stored chunk vectors reduced to a
// few dimensions (a principal component analysis), the data behind the
// dashboard's map. The projection basis is cached in a file beside the
// archive so a search can place its query and hits in the same space.
package vecmap

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wamra/session-index/internal/pca"
	"github.com/wamra/session-index/internal/store"
)

// Schema names the export document.
const Schema = "vectors/1"

// Limits of an export.
const (
	DefaultLimit   = 20000
	MaxLimit       = 200000
	DefaultOutDims = 2
	MaxOutDims     = 32
)

// basisMax is the number of vectors the basis is fitted on (a deterministic
// even sample, whatever --limit is; the export is projected in a second
// streaming pass). A var so a test can use a small sample.
var basisMax = 20000

// basisTolerance is how far the vector count may drift from the count the
// cached basis was fitted at before the basis is fitted again.
const basisTolerance = 0.10

// basisFresh reports whether a basis fitted at fitted vectors still serves
// total vectors.
func basisFresh(fitted, total int) bool {
	return fitted > 0 && math.Abs(float64(total-fitted)) <= basisTolerance*float64(fitted)
}

// Point is one exported vector.
type Point struct {
	Key string    `json:"key"`
	V   []float64 `json:"v"`
	G   int       `json:"g"`
	K   int       `json:"k"`
	T   string    `json:"t"`
	TS  string    `json:"ts"`
}

// Doc is the vectors/1 document.
type Doc struct {
	Schema   string    `json:"schema"`
	Model    string    `json:"model"`
	Dims     int       `json:"dims"`
	Total    int       `json:"total"`
	Count    int       `json:"count"`
	Method   string    `json:"method"`
	OutDims  int       `json:"out_dims"`
	Variance []float64 `json:"variance"`
	Groups   []string  `json:"groups"`
	Kinds    []string  `json:"kinds"`
	Points   []Point   `json:"points"`
}

// Model shortens an embedder fingerprint ("provider|model|dims|prefix|v1") to
// its first three fields, "provider|model|dims".
func Model(fingerprint string) string {
	parts := strings.Split(fingerprint, "|")
	return strings.Join(parts[:min(3, len(parts))], "|")
}

// CachePath is the basis cache file of the archive at dbPath.
func CachePath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "vectors-basis.json")
}

type cacheFile struct {
	Schema      string     `json:"schema"`
	Fingerprint string     `json:"fingerprint"`
	Total       int        `json:"total"` // vector count when the basis was fitted
	Basis       *pca.Basis `json:"basis"`
}

const cacheSchema = "vectors-basis/2"

// LoadBasis returns the cached basis (up to MaxOutDims components; the first
// two are the map) when it was fitted for the embedder fingerprint and
// vector size, or nil. A search uses it to place a query and its hits in
// the space every export draws.
func LoadBasis(dbPath, fingerprint string, dims int) *pca.Basis {
	c := readCache(dbPath)
	if c == nil || c.Fingerprint != fingerprint || c.Basis == nil || c.Basis.Dims != dims || c.Basis.Out() < 2 {
		return nil
	}
	return c.Basis
}

func readCache(dbPath string) *cacheFile {
	b, err := os.ReadFile(CachePath(dbPath))
	if err != nil {
		return nil
	}
	var c cacheFile
	if json.Unmarshal(b, &c) != nil || c.Schema != cacheSchema || c.Basis == nil {
		return nil
	}
	if len(c.Basis.Mean) != c.Basis.Dims || len(c.Basis.Variance) != len(c.Basis.Comp) {
		return nil
	}
	for _, comp := range c.Basis.Comp {
		if len(comp) != c.Basis.Dims {
			return nil
		}
	}
	return &c
}

func writeCache(dbPath string, c cacheFile) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	p := CachePath(dbPath)
	tmp := fmt.Sprintf("%s.tmp-%d", p, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Opts are the export options.
type Opts struct {
	Limit, OutDims int
	// DBPath is the archive file; the basis cache sits beside it.
	DBPath string
	// Warn receives a non-fatal problem (the cache could not be written).
	Warn func(string)
}

// Total counts the stored vectors.
func Total(ctx context.Context, st *store.Store) (int, error) {
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunk_vec`).Scan(&n); err == nil {
		return n, nil
	}
	// An archive whose chunk_vec is still the vec0 table of earlier versions.
	n = 0
	err := scan(ctx, st, 0, func(*store.VecRow) error { n++; return nil })
	return n, err
}

// scan streams the stored vectors in one read transaction.
func scan(ctx context.Context, st *store.Store, dims int, fn func(*store.VecRow) error) error {
	tx, err := st.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return store.ScanVectors(ctx, tx, store.VecFilter{Meta: true, Dims: dims}, fn)
}

// sampler picks want of total consecutive rows evenly (row j is kept when
// floor((j+1)*want/total) exceeds floor(j*want/total)), deterministically.
func sampler(total, want int) func(j int) bool {
	if want >= total {
		return func(int) bool { return true }
	}
	return func(j int) bool {
		return int(int64(j+1)*int64(want)/int64(total)) > int(int64(j)*int64(want)/int64(total))
	}
}

type rowMeta struct {
	id            int64
	project, kind string
	ts            int64
}

func decode(b []byte, dst []float32) {
	for i := range dst {
		dst[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
}

func finite(v []float32) bool {
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return false
		}
	}
	return true
}

// Export samples the vectors, fits (or loads) the basis and projects the
// sample. fingerprint is the archive's embedder fingerprint.
func Export(ctx context.Context, st *store.Store, fingerprint string, o Opts) (*Doc, error) {
	if o.Limit <= 0 || o.Limit > MaxLimit {
		return nil, fmt.Errorf("limit must be 1 to %d", MaxLimit)
	}
	if o.OutDims <= 0 || o.OutDims > MaxOutDims {
		return nil, fmt.Errorf("dims must be 1 to %d", MaxOutDims)
	}
	dims, err := store.EffectiveVecDims(st.DB())
	if err != nil {
		return nil, err
	}
	total, err := Total(ctx, st)
	if err != nil {
		return nil, err
	}
	doc := &Doc{Schema: Schema, Model: Model(fingerprint), Dims: dims, Total: total, Method: "pca",
		Variance: []float64{}, Groups: []string{}, Kinds: []string{}, Points: []Point{}}
	if total < 2 || dims == 0 {
		doc.OutDims = 0
		return doc, nil
	}
	want := min(o.Limit, total)

	// The basis does not depend on --limit or --dims: it is fitted once, on
	// a fixed-size deterministic sample, with MaxOutDims components, and
	// kept while the vector count stays within basisTolerance of the count
	// it was fitted at.
	var basis *pca.Basis
	if c := readCache(o.DBPath); c != nil && c.Fingerprint == fingerprint && c.Basis.Dims == dims && basisFresh(c.Total, total) {
		basis = c.Basis
	}
	if basis == nil {
		fitN := min(total, basisMax)
		x := make([]float32, 0, fitN*dims)
		keep := sampler(total, fitN)
		n := 0
		j := 0
		err := scan(ctx, st, dims, func(r *store.VecRow) error {
			if len(r.Embedding) != 4*dims {
				return nil
			}
			use := keep(j)
			j++
			if !use {
				return nil
			}
			v := make([]float32, dims)
			decode(r.Embedding, v)
			if !finite(v) {
				return nil
			}
			x = append(x, v...)
			n++
			return nil
		})
		if err != nil {
			return nil, err
		}
		if n < 2 {
			return doc, nil
		}
		if basis, err = pca.Fit(x, n, dims, min(MaxOutDims, dims, n-1)); err != nil {
			return nil, err
		}
		if err := writeCache(o.DBPath, cacheFile{Schema: cacheSchema, Fingerprint: fingerprint, Total: total, Basis: basis}); err != nil && o.Warn != nil {
			o.Warn(fmt.Sprintf("basis cache not written: %v", err))
		}
	}
	out := min(o.OutDims, basis.Out())
	var metas []rowMeta
	var coords [][]float64
	keep := sampler(total, want)
	v := make([]float32, dims)
	full := make([]float64, basis.Out())
	j := 0
	err = scan(ctx, st, dims, func(r *store.VecRow) error {
		if len(r.Embedding) != 4*dims {
			return nil
		}
		use := keep(j)
		j++
		if !use {
			return nil
		}
		decode(r.Embedding, v)
		if !finite(v) {
			return nil
		}
		basis.Project(v, full)
		coords = append(coords, append([]float64(nil), full[:out]...))
		metas = append(metas, rowMeta{r.ID, r.Project, firstNonEmpty(r.Role, r.Kind), r.TS})
		return nil
	})
	if err != nil {
		return nil, err
	}
	doc.OutDims = out
	doc.Variance = roundAll(basis.Variance[:out], 1e5)
	if err := fill(ctx, st, doc, metas, coords); err != nil {
		return nil, err
	}
	return doc, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func roundAll(v []float64, scale float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = math.Round(x*scale) / scale
	}
	return out
}

// fill turns the projected rows into points: legends by frequency, and each
// point's label and date from its chunk and session as search prints them.
func fill(ctx context.Context, st *store.Store, doc *Doc, metas []rowMeta, coords [][]float64) error {
	groupCount, kindCount := map[string]int{}, map[string]int{}
	for _, m := range metas {
		groupCount[groupName(m.project)]++
		kindCount[m.kind]++
	}
	groupIdx, kindIdx := legend(groupCount), legend(kindCount)
	doc.Groups, doc.Kinds = legendNames(groupCount), legendNames(kindCount)
	labels, err := labelsFor(ctx, st, metas)
	if err != nil {
		return err
	}
	doc.Points = make([]Point, len(metas))
	for i, m := range metas {
		lb := labels[m.id]
		ts := lb.ts
		if ts == "" && m.ts > 0 {
			ts = timeFromUnix(m.ts)
		}
		doc.Points[i] = Point{Key: Key(m.id), V: roundAll(coords[i], 1e5), G: groupIdx[groupName(m.project)], K: kindIdx[m.kind], T: lb.text, TS: ts}
	}
	doc.Count = len(doc.Points)
	return nil
}

// Key is the key a chunk carries in an export and in a search explanation.
func Key(chunkID int64) string { return fmt.Sprintf("%d", chunkID) }

func groupName(p string) string {
	if p == "" {
		return "(none)"
	}
	return p
}

func legendNames(count map[string]int) []string {
	names := make([]string, 0, len(count))
	for n := range count {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if count[names[i]] != count[names[j]] {
			return count[names[i]] > count[names[j]]
		}
		return names[i] < names[j]
	})
	return names
}

func legend(count map[string]int) map[string]int {
	idx := map[string]int{}
	for i, n := range legendNames(count) {
		idx[n] = i
	}
	return idx
}

type label struct{ text, ts string }

const labelRunes = 80

// labelsFor reads the label (session title, then the head of the chunk text,
// the two parts search prints) and the date of each chunk.
func labelsFor(ctx context.Context, st *store.Store, metas []rowMeta) (map[int64]label, error) {
	out := make(map[int64]label, len(metas))
	const batch = 500
	for i := 0; i < len(metas); i += batch {
		part := metas[i:min(i+batch, len(metas))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for j, m := range part {
			args[j] = m.id
		}
		rows, err := st.DB().QueryContext(ctx, `SELECT c.id, COALESCE(NULLIF(s.custom_title,''), s.title, ''), substr(c.text, 1, 400), COALESCE(c.ts,'')
			FROM chunks c LEFT JOIN sessions s ON s.session_id = c.session_id WHERE c.id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var title, text, ts string
			if err := rows.Scan(&id, &title, &text, &ts); err != nil {
				rows.Close()
				return nil, err
			}
			if len(ts) > 10 {
				ts = ts[:10]
			}
			out[id] = label{text: clip(title, strings.Join(strings.Fields(text), " ")), ts: ts}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// clip joins the session title and the chunk head into one label of at most
// labelRunes runes.
func clip(title, head string) string {
	title = strings.Join(strings.Fields(title), " ")
	s := head
	if title != "" {
		s = title
		if head != "" {
			s = title + " — " + head
		}
	}
	if r := []rune(strings.ToValidUTF8(s, "")); len(r) > labelRunes {
		return string(r[:labelRunes])
	}
	return strings.ToValidUTF8(s, "")
}
