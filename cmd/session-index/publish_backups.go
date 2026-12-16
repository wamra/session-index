package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/keys"
)

// Earlier copies of the replica, for rolling back. With publish.keep_daily or
// publish.keep_weekly set, a publish moves the replica it is about to replace
// into <replica folder>/backups as archive-YYYYMMDD.db (the UTC day it was
// published) with its manifest beside it as archive-YYYYMMDD.json, then
// removes the copies the retention no longer covers. A day keeps one copy:
// the last one replaced that day. Each copy is a whole encrypted archive that
// opens with the archive.key beside it, a copy of the folder's. A reader whose
// peer's replica fails its manifest check reads the newest copy that passes
// its own (keptCopyFor), which also covers the moment between the move and
// the new replica taking its place.
const backupsDir = "backups"

var backupRe = regexp.MustCompile(`^archive-(\d{8})\.db$`)

func backupsOn(c config.PublishConfig) bool { return c.KeepDaily > 0 || c.KeepWeekly > 0 }

func backupManifestPath(db string) string { return db[:len(db)-len(".db")] + ".json" }

func readBackupManifest(db string) (manifest, bool) {
	var m manifest
	b, err := os.ReadFile(backupManifestPath(db))
	if err != nil || json.Unmarshal(b, &m) != nil || m.Format != manifestFmt {
		return m, false
	}
	return m, true
}

// keepReplaced moves the replica in d into the backups folder before a new
// one takes its place. A replica without a manifest, or whose size does not
// match it (half synced, damaged), is not kept: why says so. Only the size is
// compared, so a copy the sync client holds online-only is not downloaded.
func keepReplaced(d string) (kept bool, why string, err error) {
	cur := filepath.Join(d, replicaName)
	fi, err := os.Stat(cur)
	if os.IsNotExist(err) {
		return false, "", nil
	} else if err != nil {
		return false, "", err
	}
	m, ok := readManifest(cur)
	if !ok {
		return false, "it has no manifest", nil
	}
	if fi.Size() != m.Size {
		return false, fmt.Sprintf("its size %d does not match its manifest (%d)", fi.Size(), m.Size), nil
	}
	ts, perr := time.Parse(time.RFC3339, m.Published)
	if perr != nil {
		return false, "its manifest has no publish time", nil
	}
	bd := filepath.Join(d, backupsDir)
	if err := os.MkdirAll(bd, 0o700); err != nil {
		return false, "", err
	}
	// The key beside the copies, so each one opens where it lies.
	if kb, err := os.ReadFile(filepath.Join(d, keys.FileName)); err != nil {
		return false, "", err
	} else if old, _ := os.ReadFile(filepath.Join(bd, keys.FileName)); !bytes.Equal(old, kb) {
		if err := writeFileAtomic(filepath.Join(bd, keys.FileName), kb, 0o600); err != nil {
			return false, "", err
		}
	}
	dst := filepath.Join(bd, "archive-"+ts.UTC().Format("20060102")+".db")
	// The day's earlier manifest goes away first, so a stop between the steps
	// never leaves a copy beside a manifest that describes another one.
	os.Remove(backupManifestPath(dst))
	if err := os.Rename(cur, dst); err != nil {
		return false, "", err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false, "", err
	}
	return true, "", writeFileAtomic(backupManifestPath(dst), append(b, '\n'), 0o600)
}

// keptCopyFor returns the newest kept copy of the replica at path that
// matches its own manifest and was written with the key beside it, and the
// day it was published.
func keptCopyFor(replica string) (path, day string, ok bool) {
	if filepath.Base(replica) != replicaName {
		return "", "", false
	}
	d := filepath.Dir(replica)
	id, err := keys.ID(filepath.Join(d, backupsDir, keys.FileName))
	if err != nil {
		return "", "", false
	}
	days := listBackups(d)
	for i := len(days) - 1; i >= 0; i-- {
		p := filepath.Join(d, backupsDir, "archive-"+days[i]+".db")
		m, has := readBackupManifest(p)
		if !has || m.KeyID != id {
			continue
		}
		if good, _ := matchesManifest(p, m); good {
			return p, days[i][:4] + "-" + days[i][4:6] + "-" + days[i][6:], true
		}
	}
	return "", "", false
}

// listBackups returns the days (YYYYMMDD) that have a backup, oldest first.
func listBackups(d string) []string {
	es, err := os.ReadDir(filepath.Join(d, backupsDir))
	if err != nil {
		return nil
	}
	var days []string
	for _, e := range es {
		if m := backupRe.FindStringSubmatch(e.Name()); m != nil && !e.IsDir() {
			if _, err := time.Parse("20060102", m[1]); err == nil {
				days = append(days, m[1])
			}
		}
	}
	sort.Strings(days)
	return days
}

// backupsToPrune returns the days to remove: all but the newest daily days,
// and the newest day of each of the newest weekly ISO weeks.
func backupsToPrune(days []string, daily, weekly int) []string {
	sorted := append([]string(nil), days...)
	sort.Sort(sort.Reverse(sort.StringSlice(sorted)))
	keep := map[string]bool{}
	weeks := map[string]bool{}
	for i, d := range sorted {
		if i < daily {
			keep[d] = true
		}
		t, err := time.Parse("20060102", d)
		if err != nil {
			keep[d] = true // not ours to judge
			continue
		}
		y, w := t.ISOWeek()
		wk := fmt.Sprintf("%d-%02d", y, w)
		if !weeks[wk] && len(weeks) < weekly {
			weeks[wk] = true
			keep[d] = true
		}
	}
	var drop []string
	for _, d := range sorted {
		if !keep[d] {
			drop = append(drop, d)
		}
	}
	return drop
}

// pruneBackups removes the backups the retention no longer covers. It touches
// only archive-YYYYMMDD.db files and their manifests.
func pruneBackups(d string, c config.PublishConfig, errw io.Writer) {
	bd := filepath.Join(d, backupsDir)
	for _, day := range backupsToPrune(listBackups(d), c.KeepDaily, c.KeepWeekly) {
		db := filepath.Join(bd, "archive-"+day+".db")
		if err := os.Remove(db); err != nil {
			fmt.Fprintf(errw, "publish: remove old backup %s: %v\n", db, err)
			continue
		}
		os.Remove(backupManifestPath(db))
	}
}

// doctorBackups prints the kept copies, when there are any or retention is on.
func doctorBackups(cfg config.Config, d string, out io.Writer) {
	days := listBackups(d)
	if len(days) == 0 && !backupsOn(cfg.Publish) {
		return
	}
	var size int64
	for _, day := range days {
		if fi, err := os.Stat(filepath.Join(d, backupsDir, "archive-"+day+".db")); err == nil {
			size += fi.Size()
		}
	}
	pretty := func(day string) string { return day[:4] + "-" + day[4:6] + "-" + day[6:] }
	policy := fmt.Sprintf("keeping %d daily, %d weekly", cfg.Publish.KeepDaily, cfg.Publish.KeepWeekly)
	if !backupsOn(cfg.Publish) {
		policy = "retention off: these are no longer rotated or removed"
	}
	if len(days) == 0 {
		fmt.Fprintf(out, "publish: backups: none yet (%s)\n", policy)
		return
	}
	fmt.Fprintf(out, "publish: backups: %d kept, %s to %s, %s (%s)\n", len(days), pretty(days[0]), pretty(days[len(days)-1]), humanBytes(size), policy)
}
