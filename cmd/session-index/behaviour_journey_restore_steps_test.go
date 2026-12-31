package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cucumber/godog"
)

func subagentPath() string {
	return filepath.Join(bw.root, "proj", tsid, "subagents", "agent-a1.jsonl")
}

func restoreSteps(sc *godog.ScenarioContext) {
	sc.Step(`^no chunk of a superseded line is left$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM chunks c JOIN records r ON r.id=c.record_id WHERE r.superseded=1`)
		if err == nil && n != 0 {
			var kinds string
			if db, done, e := bw.readDB(); e == nil {
				db.QueryRow(`SELECT group_concat(c.kind) FROM chunks c JOIN records r ON r.id=c.record_id WHERE r.superseded=1`).Scan(&kinds)
				done()
			}
			err = fmt.Errorf("%d chunks of superseded lines are left (kinds %s)", n, kinds)
		}
		return err
	})
	sc.Step(`^no vector is left without its chunk$`, func() error {
		n, err := bw.count(`SELECT count(*) FROM chunk_vec WHERE id NOT IN (SELECT id FROM chunks)`)
		if err == nil && n != 0 {
			err = fmt.Errorf("%d stored vectors belong to no chunk", n)
		}
		return err
	})
	var folder string
	newFolder := func() (string, error) {
		d, err := os.MkdirTemp("", "bddrestore")
		if err == nil {
			bw.release = append(bw.release, func() { os.RemoveAll(d) })
		}
		return d, err
	}
	sc.Step(`^the transcript gets an edit of "([^"]+)"$`, func(file string) error {
		jw.seq++
		id := fmt.Sprintf("te%d", jw.seq)
		a := fmt.Sprintf(`{"type":"assistant","uuid":"e-a%d","sessionId":%q,"timestamp":"2026-03-05T01:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Edit","input":{"file_path":%q,"old_string":"a()","new_string":"b()"}}]}}`, jw.seq, tsid, id, file)
		u := fmt.Sprintf(`{"type":"user","uuid":"e-u%d","sessionId":%q,"timestamp":"2026-03-05T01:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, jw.seq, tsid, id)
		return appendTo(transcriptPath(), a+"\n"+u+"\n")
	})
	sc.Step(`^the files listed are "([^"]*)"$`, func(want string) error {
		var doc struct {
			Changes []struct {
				FilePath string `json:"file_path"`
			} `json:"changes"`
		}
		if err := json.Unmarshal([]byte(bw.last.out), &doc); err != nil {
			return fmt.Errorf("files printed no JSON (%v): %s", err, bw.last.out)
		}
		seen := map[string]bool{}
		var got []string
		for _, c := range doc.Changes {
			if !seen[c.FilePath] {
				seen[c.FilePath] = true
				got = append(got, c.FilePath)
			}
		}
		sort.Strings(got)
		if strings.Join(got, ",") != want {
			return fmt.Errorf("files lists %q, want %q", got, want)
		}
		return nil
	})

	sc.Step(`^a restore folder that already holds the session's transcript$`, func() error {
		d, err := newFolder()
		if err != nil {
			return err
		}
		folder = d
		p := filepath.Join(d, "proj", tsid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte("mine\n"), 0o644)
	})
	sc.Step(`^I restore the session into (?:that|a new) folder$`, func() error {
		if folder == "" {
			d, err := newFolder()
			if err != nil {
				return err
			}
			folder = d
		}
		bw.run("restore", tsid, "--to", folder)
		return nil
	})
	sc.Step(`^the restore folder holds only that transcript$`, func() error {
		var files []string
		filepath.Walk(folder, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() {
				files = append(files, p)
			}
			return nil
		})
		b, _ := os.ReadFile(filepath.Join(folder, "proj", tsid+".jsonl"))
		if len(files) != 1 || string(b) != "mine\n" {
			return fmt.Errorf("the folder holds %v, and the transcript says %q", files, b)
		}
		return nil
	})
	sc.Step(`^the session has a subagent transcript$`, func() error {
		p := subagentPath()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		l := fmt.Sprintf(`{"type":"user","uuid":"s-1","sessionId":%q,"isSidechain":true,"agentId":"a1","timestamp":"2026-03-04T00:00:05Z","message":{"role":"user","content":"Look for the warbler nest near the old oak tree"}}`, tsid)
		return os.WriteFile(p, []byte(l+"\n"), 0o644)
	})
	sc.Step(`^the main and the subagent transcript are restored byte for byte$`, func() error {
		for _, src := range []string{transcriptPath(), subagentPath()} {
			rel, err := filepath.Rel(bw.root, src)
			if err != nil {
				return err
			}
			want, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			got, err := os.ReadFile(filepath.Join(folder, rel))
			if err != nil {
				return fmt.Errorf("%s was not restored: %v (restore printed %q)", rel, err, bw.last.out)
			}
			if !bytes.Equal(got, want) {
				return fmt.Errorf("%s differs after restore", rel)
			}
		}
		return nil
	})
}
