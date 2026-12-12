package store

import (
	"math/rand"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ncruces/go-sqlite3/util/vfsutil"
	"github.com/ncruces/go-sqlite3/vfs"
	"github.com/ncruces/go-sqlite3/vfs/adiantum"
)

// A recording and fault-injecting VFS for the durability tests.
//
// The driver lets a test register its own VFS wrapping the default one
// (vfs.Register, vfsutil.WrapOpenFilename). The recorder sits directly on
// the OS VFS, below the Adiantum layer of an encrypted archive, so it sees
// exactly the bytes that reach the disk: every write, truncate, fsync and
// delete of the main database, its -wal and its -journal, in order.
//
// Two uses:
//   - crash images: the log is replayed up to a chosen point under a model of
//     what a power cut keeps (everything fsynced; of the rest, nothing, a
//     prefix, or a random subset torn at sector granularity), see buildImage;
//   - fault injection: a hook may fail or shorten any operation.
//
// Files are told apart by the base name of the database (durCtls), so every
// archive of a test uses its own control block.

type opKind int

const (
	opCreate opKind = iota
	opWrite
	opTruncate
	opSync
	opDelete
)

type ioOp struct {
	kind    opKind
	file    string // "", "-wal" or "-journal"
	off     int64
	data    []byte
	size    int64 // truncate
	dirSync bool  // delete with a directory fsync: a barrier for that file
}

// ioFault makes an operation fail. For a write, n bytes of the data still
// reach the file first (a short or torn write).
type ioFault struct {
	err error
	n   int
}

type ioCtl struct {
	mu     sync.Mutex
	record bool
	log    []ioOp
	// hook is called, under the control block's lock, before an operation
	// reaches the file; a non-nil result fails it. It must not call back.
	hook func(op *ioOp) *ioFault
}

func (c *ioCtl) pos() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.log)
}

func (c *ioCtl) snapshotLog() []ioOp {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ioOp(nil), c.log...)
}

// before logs the operation and runs the hook.
func (c *ioCtl) before(op ioOp) *ioFault {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hook != nil {
		if f := c.hook(&op); f != nil {
			return f
		}
	}
	if c.record {
		if op.data != nil {
			op.data = append([]byte(nil), op.data...)
		}
		c.log = append(c.log, op)
	}
	return nil
}

var durCtls sync.Map // base file name of a database -> *ioCtl

// durFile maps the path SQLite opens to (control block, suffix).
func durFile(path string) (*ioCtl, string) {
	base := filepath.Base(path)
	suffix := ""
	for _, s := range []string{"-wal", "-journal"} {
		if strings.HasSuffix(base, s) {
			base, suffix = strings.TrimSuffix(base, s), s
		}
	}
	if v, ok := durCtls.Load(base); ok {
		return v.(*ioCtl), suffix
	}
	return nil, ""
}

type recVFS struct{ vfs.VFS }

func (r recVFS) Open(name string, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	file, fl, err := vfsutil.WrapOpen(r.VFS, name, flags)
	return r.wrap(name, file, fl, flags, err)
}

func (r recVFS) OpenFilename(name *vfs.Filename, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	file, fl, err := vfsutil.WrapOpenFilename(r.VFS, name, flags)
	return r.wrap(name.String(), file, fl, flags, err)
}

func (r recVFS) wrap(name string, file vfs.File, fl, in vfs.OpenFlag, err error) (vfs.File, vfs.OpenFlag, error) {
	if err != nil || name == "" || fl&(vfs.OPEN_MAIN_DB|vfs.OPEN_WAL|vfs.OPEN_MAIN_JOURNAL) == 0 {
		return file, fl, err
	}
	ctl, suffix := durFile(name)
	if ctl == nil {
		return file, fl, err
	}
	if in&vfs.OPEN_CREATE != 0 {
		ctl.before(ioOp{kind: opCreate, file: suffix})
	}
	return &recFile{File: file, ctl: ctl, suffix: suffix}, fl, nil
}

func (r recVFS) Delete(name string, syncDir bool) error {
	if ctl, suffix := durFile(name); ctl != nil {
		if f := ctl.before(ioOp{kind: opDelete, file: suffix, dirSync: syncDir}); f != nil {
			return f.err
		}
	}
	return r.VFS.Delete(name, syncDir)
}

type recFile struct {
	vfs.File
	ctl    *ioCtl
	suffix string
}

func (f *recFile) WriteAt(p []byte, off int64) (int, error) {
	if fault := f.ctl.before(ioOp{kind: opWrite, file: f.suffix, off: off, data: p}); fault != nil {
		n := 0
		if fault.n > 0 {
			n = fault.n
			if n > len(p) {
				n = len(p)
			}
			f.File.WriteAt(p[:n], off)
		}
		return n, fault.err
	}
	return f.File.WriteAt(p, off)
}

func (f *recFile) Truncate(size int64) error {
	if fault := f.ctl.before(ioOp{kind: opTruncate, file: f.suffix, size: size}); fault != nil {
		return fault.err
	}
	return f.File.Truncate(size)
}

func (f *recFile) Sync(flags vfs.SyncFlag) error {
	if fault := f.ctl.before(ioOp{kind: opSync, file: f.suffix}); fault != nil {
		return fault.err
	}
	return f.File.Sync(flags)
}

// The optional interfaces SQLite probes for are passed on to the real file.

func (f *recFile) Unwrap() vfs.File { return f.File }

func (f *recFile) SharedMemory() vfs.SharedMemory { return vfsutil.WrapSharedMemory(f.File) }

func (f *recFile) LockState() vfs.LockLevel { return vfsutil.WrapLockState(f.File) }

func (f *recFile) PersistWAL() bool { return vfsutil.WrapPersistWAL(f.File) }

func (f *recFile) SetPersistWAL(b bool) { vfsutil.WrapSetPersistWAL(f.File, b) }

func (f *recFile) PowersafeOverwrite() bool { return vfsutil.WrapPowersafeOverwrite(f.File) }

func (f *recFile) SetPowersafeOverwrite(b bool) { vfsutil.WrapSetPowersafeOverwrite(f.File, b) }

func (f *recFile) ChunkSize(n int) { vfsutil.WrapChunkSize(f.File, n) }

func (f *recFile) SizeHint(n int64) error { return vfsutil.WrapSizeHint(f.File, n) }

func (f *recFile) HasMoved() (bool, error) { return vfsutil.WrapHasMoved(f.File) }

func (f *recFile) Overwrite() error { return vfsutil.WrapOverwrite(f.File) }

func (f *recFile) CommitPhaseTwo() error { return vfsutil.WrapCommitPhaseTwo(f.File) }

func (f *recFile) CheckpointStart() { vfsutil.WrapCheckpointStart(f.File) }

func (f *recFile) CheckpointDone() { vfsutil.WrapCheckpointDone(f.File) }

func (f *recFile) Pragma(name, value string) (string, error) {
	return vfsutil.WrapPragma(f.File, name, value)
}

const (
	durOSVFS  = "dur-os"
	durAdiVFS = "dur-adiantum"
)

var registerDurVFS = sync.OnceFunc(func() {
	rec := recVFS{vfs.Find("")}
	vfs.Register(durOSVFS, rec)
	vfs.Register(durAdiVFS, adiantum.Wrap(rec, nil))
})

// ---- crash images ----

// imgModel says what survives of the operations after the last fsync of a
// file when the power is cut.
type imgModel int

const (
	// imgDurableOnly keeps only what was fsynced.
	imgDurableOnly imgModel = iota
	// imgPrefix keeps a random prefix of the unsynced operations of a file,
	// the last of them possibly torn.
	imgPrefix
	// imgSubset keeps each unsynced operation or sector independently: the
	// worst case a disk that reorders and tears writes can produce.
	imgSubset
)

func (m imgModel) String() string {
	return [...]string{"durable-only", "prefix", "subset"}[m]
}

// buildImage replays log[:cut] into the files a crash at that point leaves.
//
// Model of the file system:
//   - File data: the writes and truncates of a file up to its last fsync always
//     survive. The later ones follow model: none (durable-only), a random
//     prefix with the last one torn (prefix), or each independently (subset).
//     A torn write keeps a random subset of its sectors.
//   - Names: creating a file and deleting one are ordered like the journal of
//     a metadata-journaling file system (ext4, xfs, APFS, NTFS): those before
//     the last fsync of any file (a delete with a directory fsync counts as
//     one) are durable; of the later ones a random prefix survives. A file
//     that is deleted and created again is a new file (inode): writes to the
//     new one never land in the old one's data.
//
// A nil entry in the result is a file that does not exist.
func buildImage(log []ioOp, cut int, model imgModel, sector int64, rng *rand.Rand) map[string][]byte {
	lastSync := map[string]int{}
	lastAny := -1
	for i := 0; i < cut; i++ {
		if op := log[i]; op.kind == opSync || (op.kind == opDelete && op.dirSync) {
			lastSync[op.file] = i
			lastAny = i
		}
	}
	// instance (inode) of every operation, and the namespace operations
	inst := make([]int, cut)
	isNS := make([]bool, cut)
	exists := map[string]bool{}
	cur := map[string]int{}
	next := 0
	var ns []int
	unsynced := map[string]int{}
	for i := 0; i < cut; i++ {
		op := log[i]
		switch op.kind {
		case opCreate:
			if !exists[op.file] {
				exists[op.file] = true
				next++
				cur[op.file] = next
				isNS[i] = true
				ns = append(ns, i)
			}
		case opDelete:
			exists[op.file] = false
			isNS[i] = true
			ns = append(ns, i)
		case opWrite, opTruncate:
			if !exists[op.file] { // written without a create op: an instance of its own
				exists[op.file] = true
				next++
				cur[op.file] = next
				isNS[i] = false
			}
			if l, ok := lastSync[op.file]; !ok || i > l {
				unsynced[op.file]++
			}
		}
		inst[i] = cur[op.file]
	}
	// how many of the namespace operations after lastAny survive
	nsKeep := map[int]bool{}
	var late []int
	for _, i := range ns {
		if i <= lastAny {
			nsKeep[i] = true
		} else {
			late = append(late, i)
		}
	}
	if model != imgDurableOnly {
		for _, i := range late[:rng.Intn(len(late)+1)] {
			nsKeep[i] = true
		}
	}
	keepData := map[string]int{}
	if model == imgPrefix {
		for f, n := range unsynced {
			keepData[f] = rng.Intn(n + 1)
		}
	}

	type fstate struct {
		exists bool
		inst   int
		data   []byte
	}
	files := map[string]*fstate{}
	get := func(name string) *fstate {
		if files[name] == nil {
			files[name] = &fstate{}
		}
		return files[name]
	}
	seen := map[string]int{}
	for i := 0; i < cut; i++ {
		op := log[i]
		f := get(op.file)
		switch op.kind {
		case opSync:
		case opCreate:
			if isNS[i] && nsKeep[i] {
				f.exists, f.inst, f.data = true, inst[i], nil
			}
		case opDelete:
			if nsKeep[i] {
				f.exists, f.inst, f.data = false, 0, nil
			}
		case opWrite, opTruncate:
			if !f.exists || f.inst != inst[i] {
				// its file was never created in this image (or is a newer one)
				continue
			}
			var tear *rand.Rand
			if l, ok := lastSync[op.file]; !ok || i > l {
				ord := seen[op.file]
				seen[op.file]++
				switch model {
				case imgDurableOnly:
					continue
				case imgPrefix:
					if ord > keepData[op.file] {
						continue
					}
					if ord == keepData[op.file] {
						tear = rng
					}
				case imgSubset:
					tear = rng
				}
			}
			applyData(f.data, op, tear, sector, func(b []byte) { f.data = b })
		}
	}
	out := map[string][]byte{}
	for name, f := range files {
		if f.exists {
			if f.data == nil {
				f.data = []byte{}
			}
			out[name] = f.data
		}
	}
	return out
}

// applyData applies a write or truncate to data. With tear set a write keeps
// a random subset of its sectors and a truncate happens with probability 1/2.
func applyData(data []byte, op ioOp, tear *rand.Rand, sector int64, set func([]byte)) {
	if op.kind == opTruncate {
		if tear != nil && tear.Intn(2) == 0 {
			return
		}
		if int64(len(data)) >= op.size {
			set(data[:op.size])
		} else {
			set(append(data, make([]byte, op.size-int64(len(data)))...))
		}
		return
	}
	put := func(off int64, p []byte) {
		if end := off + int64(len(p)); int64(len(data)) < end {
			data = append(data, make([]byte, end-int64(len(data)))...)
		}
		copy(data[off:], p)
		set(data)
	}
	if tear == nil {
		put(op.off, op.data)
		return
	}
	for start := int64(0); start < int64(len(op.data)); {
		abs := op.off + start
		n := (abs/sector+1)*sector - abs // up to the next sector boundary
		if start+n > int64(len(op.data)) {
			n = int64(len(op.data)) - start
		}
		if tear.Intn(2) == 0 {
			put(abs, op.data[start:start+n])
		}
		start += n
	}
}
