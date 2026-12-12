package store

import (
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/keys"
)

// TestRecordedOpenMatchesProduction: the recording opener of the durability
// tests must ask for the same pragmas as OpenWith, or the crash-image tests
// would test a different configuration than the archive uses.
func TestRecordedOpenMatchesProduction(t *testing.T) {
	forEncryption(t, func(t *testing.T, enc bool) {
		path := durArchive(t, enc)
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		get := func(q string, db *sql.DB) string {
			var v string
			if err := db.QueryRow(q).Scan(&v); err != nil {
				t.Fatal(err)
			}
			return v
		}
		rdb, err := openRecorded(filepath.Join(filepath.Dir(path), "rec.sqlite"), &ioCtl{}, JournalMode, enc)
		if err != nil {
			t.Fatal(err)
		}
		defer rdb.Close()
		for _, q := range []string{`PRAGMA synchronous`, `PRAGMA journal_mode`, `PRAGMA busy_timeout`} {
			if p, r := get(q, st.DB()), get(q, rdb); p != r {
				t.Errorf("%s: production %q, recorded opener %q", q, p, r)
			}
		}
		if got := get(`PRAGMA synchronous`, st.DB()); got != "2" {
			t.Errorf("production synchronous = %s, want 2 (FULL): an acknowledged commit is only durable with FULL", got)
		}
		if got := get(`PRAGMA journal_mode`, st.DB()); got != "wal" {
			t.Errorf("production journal_mode = %s, want wal", got)
		}
	})
}

type ackPoint struct {
	id       string
	seq, pos int
}

// recordWorkload runs batches commits through the recording VFS, with
// explicit checkpoints between them (and an automatic one every 150 WAL
// pages, much lower than the default, to cross many checkpoint boundaries),
// closes the database cleanly and returns the log of file operations. Each
// ack holds the log position right after its commit returned.
func recordWorkload(t *testing.T, path string, enc bool, journal string, batches int, seed int64) (*ioCtl, []ackPoint) {
	t.Helper()
	ctl := &ioCtl{record: true}
	db, err := openRecorded(path, ctl, journal, enc)
	if err != nil {
		t.Fatal(err)
	}
	if journal == "WAL" {
		if _, err := db.Exec(`PRAGMA wal_autocheckpoint=150`); err != nil {
			t.Fatal(err)
		}
	}
	w, err := newDurWriter(db, "img", seed)
	if err != nil {
		t.Fatal(err)
	}
	var acks []ackPoint
	for i := 0; i < batches; i++ {
		s := w.seq
		if err := w.commit(); err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
		acks = append(acks, ackPoint{"img", s, ctl.pos()})
		if journal == "WAL" && i%40 == 39 {
			mode := []string{"TRUNCATE", "RESTART", "PASSIVE"}[(i/40)%3]
			if _, err := db.Exec(`PRAGMA wal_checkpoint(` + mode + `)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return ctl, acks
}

// writeImage materializes an image in a new folder and returns the archive path.
func writeImage(t *testing.T, srcPath string, enc bool, img map[string][]byte, keep, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if keep != "" {
		dir = filepath.Join(keep, t.Name(), name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "archive.sqlite")
	for suffix, b := range img {
		if err := os.WriteFile(path+suffix, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if enc {
		b, err := os.ReadFile(keys.Path(srcPath))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keys.Path(path), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func ackedUpTo(acks []ackPoint, cut int) durAck {
	a := durAck{}
	for _, k := range acks {
		if k.pos <= cut {
			a[k.id] = append(a[k.id], k.seq)
		}
	}
	return a
}

// TestCrashImages replays the recorded file operations of a writer up to
// random points and models what a power cut leaves on the disk (see
// buildImage). Every image taken after the first acknowledged commit must
// open through the production Open, pass the full archive check, hold every
// batch acknowledged before the cut point, and accept a new write.
//
// It covers WAL archives and, since older archives may still be in rollback
// journal mode, DELETE-journal archives with a hot journal, in plaintext and
// encrypted form. It claims: with synchronous=FULL a commit that returned has
// its data behind an fsync (the "durable-only" model drops everything else),
// and the recovery of SQLite and of the Adiantum layer tolerates the loss,
// reordering and sector-level tearing of everything not fsynced. It does not
// claim anything about directory entries (a created file is assumed durable
// once the file itself was fsynced), about storage that reorders across an
// fsync, or about bit rot.
func TestCrashImages(t *testing.T) {
	forEncryption(t, func(t *testing.T, enc bool) {
		for _, journal := range []string{"WAL", "DELETE"} {
			t.Run(journal, func(t *testing.T) { crashImages(t, enc, journal) })
		}
	})
}

func crashImages(t *testing.T, enc bool, journal string) {
	seed := durSeed(t)
	rng := rand.New(rand.NewSource(seed))
	path := durArchive(t, enc)
	batches := durScale(90, 400)
	ctl, acks := recordWorkload(t, path, enc, journal, batches, seed)
	log := ctl.snapshotLog()
	var syncs []int
	var bytesLogged, nWrites int
	for i, op := range log {
		switch op.kind {
		case opSync:
			syncs = append(syncs, i)
		case opWrite:
			bytesLogged += len(op.data)
			nWrites++
		}
	}
	t.Logf("%s, encrypted=%v: %d file operations (%d writes, %d MB, %d fsyncs), %d acknowledged batches", journal, enc, len(log), nWrites, bytesLogged>>20, len(syncs), len(acks))
	if len(syncs) < batches {
		t.Fatalf("only %d fsyncs for %d commits: is synchronous=FULL in effect?", len(syncs), batches)
	}
	keep := os.Getenv("SI_DURABILITY_KEEP")
	n := durScale(30, 250)
	var preAck, opened, soft, strictN, strictTotal int
	var models [3]int
	for i := 0; i < n; i++ {
		var cut int
		if i%2 == 0 {
			cut = 1 + rng.Intn(len(log))
		} else {
			// right around an fsync: the windows crash consistency depends on
			cut = syncs[rng.Intn(len(syncs))] + rng.Intn(3)
			if cut > len(log) {
				cut = len(log)
			}
		}
		model := imgModel(rng.Intn(3))
		sector := int64(512)
		if rng.Intn(2) == 0 {
			sector = 4096
		}
		models[model]++
		img := buildImage(log, cut, model, sector, rng)
		acked := promised(journal, ackedUpTo(acks, cut))
		// The Adiantum layer advertises 4 KiB atomic writes to SQLite (it rewrites a
		// whole cipher block per write, and a WAL frame shares blocks with its
		// neighbours). A disk that tears below that breaks the promise, so for an
		// encrypted archive such images are reported but do not fail the test.
		strict := !enc || sector >= 4096
		if strict {
			strictTotal++
		}
		fail := func(format string, a ...any) {
			if strict {
				t.Errorf(format, a...)
				return
			}
			soft++
			if soft <= 3 {
				t.Logf("sub-4K tearing (not enforced for encrypted archives): "+format, a...)
			}
		}
		desc := fmt.Sprintf("%s enc=%v image %d: cut %d/%d model=%s sector=%d, %d acknowledged batches before the cut (seed %d)", journal, enc, i, cut, len(log), model, sector, acked.total(), seed)
		ip := writeImage(t, path, enc, img, keep, fmt.Sprintf("img%03d", i))
		st, err := Open(ip)
		if err != nil {
			if acked.total() == 0 {
				preAck++ // a crash while the archive was being created leaves nothing to recover
				continue
			}
			fail("%s: open: %v\n%s", desc, err, describeCut(log, cut, img))
			continue
		}
		opened++
		if strict {
			strictN++
		}
		res, err := checkArchive(st.DB(), acked)
		if err != nil {
			fail("%s: %d whole batches present:\n%v\n%s", desc, res.Batches, err, describeCut(log, cut, img))
			st.Close()
			continue
		}
		// the recovered archive takes writes
		w, werr := newDurWriter(st.DB(), "post", seed)
		if werr == nil {
			werr = w.commit()
		}
		if werr != nil {
			fail("%s: write after recovery: %v", desc, werr)
		} else {
			acked["post"] = []int{0}
			if _, err := checkArchive(st.DB(), acked); err != nil {
				fail("%s: after a write on the recovered archive:\n%v", desc, err)
			}
		}
		st.Close()
	}
	t.Logf("%d images (durable-only %d, prefix %d, subset %d): %d opened and checked, %d cut before the first acknowledged commit", n, models[0], models[1], models[2], opened, preAck)
	if soft > 0 {
		t.Logf("%d images torn below 4 KiB could not be recovered or checked cleanly (encrypted archive, see the comment above)", soft)
	}
	if strictN < strictTotal*3/4 {
		t.Errorf("only %d of %d images were checkable", strictN, strictTotal)
	}

	// a few images are opened by two processes at once (the hot WAL or hot
	// journal is recovered by whichever gets there first)
	if testing.Short() || t.Failed() {
		return
	}
	ps := newDurProcs(t)
	for i := 0; i < 3; i++ {
		cut := syncs[len(syncs)/2+i*7] + 1
		img := buildImage(log, cut, imgPrefix, 4096, rng)
		ip := writeImage(t, path, enc, img, keep, fmt.Sprintf("hot%d", i))
		acked := promised(journal, ackedUpTo(acks, cut))
		var sb strings.Builder
		var ids []string
		for id := range acked {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			for _, s := range acked[id] {
				fmt.Fprintf(&sb, "%s %d\n", id, s)
			}
		}
		ledger := ip + ".ledger"
		os.WriteFile(ledger, []byte(sb.String()), 0o600)
		a := ps.start("open", "SI_DUR_PATH="+ip, "SI_DUR_LEDGERS="+ledger, "SI_DUR_MAXSECS=60")
		b := ps.start("open", "SI_DUR_PATH="+ip, "SI_DUR_LEDGERS="+ledger, "SI_DUR_MAXSECS=60")
		ok := 0
		for _, p := range []*durProc{a, b} {
			code, out := ps.wait(p)
			switch {
			case code == 0:
				ok++
			case journal == "DELETE" && code == 1 && strings.Contains(out, "database is locked"):
				// Converting a rollback-journal archive to WAL needs the file
				// to itself, and SQLite does not wait (busy_timeout is not
				// honoured by that pragma): the loser gets "database is locked".
				// It is transient; a hook would just run again.
				t.Logf("hot image %d: one opener got the transient error %q while the other converted the archive", i, tailStr(strings.TrimSpace(out), 120))
			default:
				t.Errorf("hot image %d (cut %d, %d acknowledged): concurrent open exit %d: %s", i, cut, acked.total(), code, tailStr(out, 500))
			}
		}
		if ok == 0 {
			t.Errorf("hot image %d: neither of two concurrent opens succeeded", i)
		}
		// afterwards the state is whole
		if st, err := Open(ip); err != nil {
			t.Errorf("hot image %d: open afterwards: %v", i, err)
		} else {
			if _, err := checkArchive(st.DB(), acked); err != nil {
				t.Errorf("hot image %d afterwards:\n%v", i, err)
			}
			st.Close()
		}
	}
}

// promised is what the image must hold of the acknowledged batches. In WAL
// mode all of them: the commit is the fsync of the -wal. In rollback-journal
// mode the commit point is the deletion of the journal, which SQLite only
// makes durable with a directory fsync under synchronous=EXTRA (FULL does not
// ask for one), so a power cut right after the newest commit may bring the
// journal back and roll that one batch back. That is documented SQLite
// behaviour, not a bug of the archive, and only affects archives that were
// never converted to WAL (the production open converts them), so DELETE
// images may miss the newest acknowledged batch, never an older one.
func promised(journal string, a durAck) durAck {
	if journal != "DELETE" {
		return a
	}
	for id, seqs := range a {
		if n := len(seqs); n > 0 {
			a[id] = seqs[:n-1]
		}
	}
	return a
}

// describeCut summarizes an image and the operations just before the cut,
// for a failure message.
func describeCut(log []ioOp, cut int, img map[string][]byte) string {
	var sb strings.Builder
	for _, f := range []string{"", "-wal", "-journal"} {
		if b, ok := img[f]; ok {
			fmt.Fprintf(&sb, "file%q=%dB ", f, len(b))
		} else {
			fmt.Fprintf(&sb, "file%q=absent ", f)
		}
	}
	sb.WriteString("\n  last operations before the cut:")
	for i := cut - 10; i < cut; i++ {
		if i < 0 {
			continue
		}
		op := log[i]
		fmt.Fprintf(&sb, "\n    #%d %s %q off=%d len=%d size=%d dirSync=%v", i, [...]string{"create", "write", "truncate", "sync", "delete"}[op.kind], op.file, op.off, len(op.data), op.size, op.dirSync)
	}
	return sb.String()
}
