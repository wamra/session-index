package vecmap

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/store"
)

const fp = "ollama|test|768|doc|v1"

// seed stores n chunks over two projects: chunk i points mostly along axis
// i%5 with a tiny offset, so a PCA has real structure to find.
func seed(t *testing.T, n int) (*store.Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.db")
	st, err := store.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	for _, s := range []struct{ id, proj, title string }{{"s1", "alpha", "First session"}, {"s2", "beta", ""}} {
		if _, err := db.Exec(`INSERT INTO sessions(session_id, project, title) VALUES (?,?,?)`, s.id, s.proj, s.title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES ('embedder_fingerprint', ?)`, fp); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for i := 1; i <= n; i++ {
		sid, proj, role := "s1", "alpha", "user"
		if i%3 == 0 {
			sid, proj, role = "s2", "beta", "assistant"
		}
		rec := 1000 + i
		db.Exec(`INSERT INTO files(id, path) VALUES (?,?)`, rec, fmt.Sprintf("f%d", i))
		db.Exec(`INSERT INTO records(id,file_id,line_no,byte_off,byte_len,session_id,ts) VALUES (?,?,1,0,0,?,?)`, rec, rec, sid, ts.Format(time.RFC3339))
		text := fmt.Sprintf("chunk number %d about topic %d", i, i%5)
		if _, err := db.Exec(`INSERT INTO chunks(id,record_id,session_id,kind,role,ts,seq,text) VALUES (?,?,?,?,?,?,0,?)`, i, rec, sid, "text", role, ts.Format(time.RFC3339), text); err != nil {
			t.Fatal(err)
		}
		v := make([]float32, store.VecDim)
		v[i%5] = 1
		v[10+i%7] = 0.1 * float32(i%11)
		if _, err := db.Exec(`INSERT INTO chunk_vec(rowid,embedding,session_id,project,kind,role,ts) VALUES (?,?,?,?,?,?,?)`,
			i, embed.VecBytes(v), sid, proj, "text", role, ts.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	return st, p
}

func export(t *testing.T, st *store.Store, p string, limit, dims int) (*Doc, []byte) {
	t.Helper()
	d, err := Export(context.Background(), st, fp, Opts{Limit: limit, OutDims: dims, DBPath: p})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d)
	return d, b
}

func TestExportShapeAndDeterminism(t *testing.T) {
	st, p := seed(t, 300)
	d, b1 := export(t, st, p, 200, 2)
	if d.Schema != Schema || d.Model != "ollama|test|768" || d.Dims != store.VecDim || d.Total != 300 || d.Count != 200 || len(d.Points) != 200 ||
		d.Method != "pca" || d.OutDims != 2 || len(d.Variance) != 2 {
		t.Fatalf("doc: %+v", d)
	}
	if d.Variance[0] < d.Variance[1] || d.Variance[0] <= 0 {
		t.Fatalf("variance %v", d.Variance)
	}
	// The sample holds 100 chunks of each project and role: ties sort by name.
	if len(d.Groups) != 2 || d.Groups[0] != "alpha" || d.Groups[1] != "beta" || len(d.Kinds) != 2 || d.Kinds[0] != "assistant" || d.Kinds[1] != "user" {
		t.Fatalf("legends %v %v", d.Groups, d.Kinds)
	}
	seen := map[string]bool{}
	for _, pt := range d.Points {
		if len(pt.V) != 2 || seen[pt.Key] || pt.TS != "2026-03-04" || pt.G < 0 || pt.G > 1 || pt.K < 0 || pt.K > 1 || len([]rune(pt.T)) > 80 || pt.T == "" {
			t.Fatalf("point %+v", pt)
		}
		seen[pt.Key] = true
	}
	// Evenly spread: the sample takes ids across the whole range.
	if first, last := d.Points[0].Key, d.Points[199].Key; first != "2" || last != "300" {
		t.Fatalf("sample range %s..%s", first, last)
	}
	// A title and a text head: session s1 has a title, s2 does not.
	for _, pt := range d.Points {
		if pt.G == 0 && pt.T[:13] != "First session" || pt.G == 1 && pt.T[:5] != "chunk" {
			t.Fatalf("label %q group %d", pt.T, pt.G)
		}
	}
	// Same index, same output (second run reads the basis from the cache).
	if _, err := os.Stat(CachePath(p)); err != nil {
		t.Fatalf("no basis cache: %v", err)
	}
	_, b2 := export(t, st, p, 200, 2)
	if string(b1) != string(b2) {
		t.Fatal("two exports differ")
	}
	os.Remove(CachePath(p))
	_, b3 := export(t, st, p, 200, 2)
	if string(b1) != string(b3) {
		t.Fatal("a refit differs from the cached run")
	}
}

func TestExportLimitAboveBasisSampleProjectsInSecondPass(t *testing.T) {
	st, p := seed(t, 300)
	old := basisMax
	basisMax = 50
	t.Cleanup(func() { basisMax = old })
	d, _ := export(t, st, p, 200, 3)
	if d.Count != 200 || d.OutDims != 3 || len(d.Points[0].V) != 3 {
		t.Fatalf("doc: count %d out %d", d.Count, d.OutDims)
	}
	// The projection of the whole export has (nearly) zero mean on the
	// first axis only when the basis fits the same rows: it is fitted on 50
	// of them, so only check it is finite and spread.
	var s, s2 float64
	for _, pt := range d.Points {
		if math.IsNaN(pt.V[0]) {
			t.Fatal("NaN coordinate")
		}
		s += pt.V[0]
		s2 += pt.V[0] * pt.V[0]
	}
	if s2 == 0 {
		t.Fatal("all points at the origin")
	}
}

func TestExportEdges(t *testing.T) {
	st, p := seed(t, 1)
	d, _ := export(t, st, p, 100, 2)
	if d.Count != 0 || d.Total != 1 || d.Points == nil || d.Groups == nil {
		t.Fatalf("one vector: %+v", d)
	}
	st, p = seed(t, 5)
	d, _ = export(t, st, p, 100, 32) // dims above what 5 rows allow are clamped
	if d.OutDims != 4 || d.Count != 5 {
		t.Fatalf("clamp: out %d count %d", d.OutDims, d.Count)
	}
	if _, err := Export(context.Background(), st, fp, Opts{Limit: 0, OutDims: 2, DBPath: p}); err == nil {
		t.Fatal("limit 0 accepted")
	}
	if _, err := Export(context.Background(), st, fp, Opts{Limit: 10, OutDims: 33, DBPath: p}); err == nil {
		t.Fatal("dims 33 accepted")
	}
}

func TestLoadBasisMatchesFingerprintAndSize(t *testing.T) {
	st, p := seed(t, 60)
	if LoadBasis(p, fp, store.VecDim) != nil {
		t.Fatal("basis before any export")
	}
	export(t, st, p, 50, 2)
	b := LoadBasis(p, fp, store.VecDim)
	if b == nil || b.Out() < 2 || b.Out() > MaxOutDims || b.Dims != store.VecDim {
		t.Fatalf("basis: %+v", b)
	}
	if LoadBasis(p, "other|model|768|x|v1", store.VecDim) != nil || LoadBasis(p, fp, 384) != nil {
		t.Fatal("basis of another embedder accepted")
	}
	// Whatever --dims an export asks, the cache holds the full basis.
	export(t, st, p, 50, 1)
	if b := LoadBasis(p, fp, store.VecDim); b == nil || b.Out() < 2 {
		t.Fatal("basis lost after a one-dimension export")
	}
	os.WriteFile(CachePath(p), []byte("{not json"), 0o644)
	if LoadBasis(p, fp, store.VecDim) != nil {
		t.Fatal("corrupt cache accepted")
	}
}

func TestModel(t *testing.T) {
	if got := Model("ollama|embeddinggemma|768|title: none | text: |v1"); got != "ollama|embeddinggemma|768" {
		t.Fatalf("got %q", got)
	}
	if Model("x") != "x" {
		t.Fatal("short fingerprint")
	}
}

func fileState(t *testing.T, p string) (time.Time, []byte) {
	t.Helper()
	fi, err := os.Stat(CachePath(p))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(CachePath(p))
	return fi.ModTime(), b
}

func TestBasisIndependentOfLimitAndDims(t *testing.T) {
	st, p := seed(t, 300)
	d32, _ := export(t, st, p, 300, 32)
	_, before := fileState(t, p)
	d2, _ := export(t, st, p, 100, 2)
	_, after := fileState(t, p)
	if string(before) != string(after) {
		t.Fatal("a different limit rewrote the basis cache")
	}
	if len(d32.Points[0].V) != d32.OutDims || d2.OutDims != 2 {
		t.Fatalf("out dims %d %d", d32.OutDims, d2.OutDims)
	}
	byKey := map[string][]float64{}
	for _, pt := range d32.Points {
		byKey[pt.Key] = pt.V
	}
	shared := 0
	for _, pt := range d2.Points {
		if v, ok := byKey[pt.Key]; ok {
			shared++
			if v[0] != pt.V[0] || v[1] != pt.V[1] {
				t.Fatalf("point %s: %v vs %v", pt.Key, v[:2], pt.V)
			}
		}
	}
	if shared == 0 {
		t.Fatal("no shared point to compare")
	}
	for i := 0; i < 2; i++ {
		if d32.Variance[i] != d2.Variance[i] {
			t.Fatalf("variance %v vs %v", d32.Variance[:2], d2.Variance)
		}
	}
}

func TestBasisKeptWhileCountGrowsUnderTenPercent(t *testing.T) {
	st, p := seed(t, 200)
	export(t, st, p, 100, 2)
	_, first := fileState(t, p)
	addChunks(t, st, 201, 215) // +7.5%
	export(t, st, p, 100, 2)
	if _, now := fileState(t, p); string(now) != string(first) {
		t.Fatal("basis refitted under 10% growth")
	}
	addChunks(t, st, 216, 230) // +15% in all
	export(t, st, p, 100, 2)
	if _, now := fileState(t, p); string(now) == string(first) {
		t.Fatal("basis kept after 10% growth")
	}
	if c := readCache(p); c == nil || c.Total != 230 {
		t.Fatalf("cache %+v", c)
	}
}

func addChunks(t *testing.T, st *store.Store, from, to int) {
	t.Helper()
	db := st.DB()
	ts := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for i := from; i <= to; i++ {
		rec := 1000 + i
		db.Exec(`INSERT INTO files(id, path) VALUES (?,?)`, rec, fmt.Sprintf("f%d", i))
		db.Exec(`INSERT INTO records(id,file_id,line_no,byte_off,byte_len,session_id,ts) VALUES (?,?,1,0,0,?,?)`, rec, rec, "s1", ts.Format(time.RFC3339))
		if _, err := db.Exec(`INSERT INTO chunks(id,record_id,session_id,kind,role,ts,seq,text) VALUES (?,?,?,?,?,?,0,?)`, i, rec, "s1", "text", "user", ts.Format(time.RFC3339), fmt.Sprintf("chunk %d", i)); err != nil {
			t.Fatal(err)
		}
		v := make([]float32, store.VecDim)
		v[i%5] = 1
		v[10+i%7] = 0.1 * float32(i%11)
		if _, err := db.Exec(`INSERT INTO chunk_vec(rowid,embedding,session_id,project,kind,role,ts) VALUES (?,?,?,?,?,?,?)`,
			i, embed.VecBytes(v), "s1", "alpha", "text", "user", ts.Unix()); err != nil {
			t.Fatal(err)
		}
	}
}
