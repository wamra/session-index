package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cucumber/godog"
)

func modelServerSteps(sc *godog.ScenarioContext) {
	setEmbed := func(mode string, ok int) {
		jw.mu.Lock()
		jw.embedMode, jw.embedOK = mode, ok
		jw.mu.Unlock()
	}
	setChat := func(mode string, ok int) {
		jw.mu.Lock()
		jw.chatMode, jw.chatOK = mode, ok
		jw.mu.Unlock()
	}
	sc.Step(`^the embedding server answers every request with (.+)$`, func(m string) error { setEmbed(m, 0); return nil })
	sc.Step(`^the embedding server drops every connection$`, func() error { setEmbed("down", 0); return nil })
	sc.Step(`^the embedding server answers properly again$`, func() error { setEmbed("", 0); return nil })
	sc.Step(`^the embedding server answers (\d+) requests? and then drops every connection$`, func(n int) error {
		setEmbed("fail after", n)
		return nil
	})
	sc.Step(`^the summarizer answers every request with (.+)$`, func(m string) error { setChat(m, 0); return nil })
	sc.Step(`^the summarizer answers (\d+) requests? and then drops every connection$`, func(n int) error {
		setChat("fail after", n)
		return nil
	})

	sc.Step(`^(\d+) chunks? (?:has its|have their) vectors?$`, func(want int) error {
		n, err := bw.count(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL`)
		if err == nil && n != want {
			err = fmt.Errorf("%d chunks have a vector, want %d", n, want)
		}
		return err
	})
	sc.Step(`^(\d+) chunks? (?:is|are) still waiting for (?:its|their) vectors?$`, func(want int) error {
		n, err := bw.count(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
		if err == nil && n != want {
			err = fmt.Errorf("%d chunks wait for a vector, want %d", n, want)
		}
		return err
	})
	sc.Step(`^(\d+) items are parked as failed, reason "([^"]*)"$`, func(want int, reason string) error {
		q, args := `SELECT count(*) FROM summaries WHERE status='failed'`, []any{}
		if reason != "-" {
			q, args = q+` AND fail_reason=?`, append(args, reason)
		}
		n, err := bw.count(q, args...)
		if err == nil && n != want {
			all, _ := bw.count(`SELECT count(*) FROM summaries WHERE status='failed'`)
			var rs string
			if db, done, e := bw.readDB(); e == nil {
				db.QueryRow(`SELECT group_concat(DISTINCT fail_reason) FROM summaries`).Scan(&rs)
				done()
			}
			err = fmt.Errorf("%d failed rows with reason %q (%d failed in all, reasons %s), want %d", n, reason, all, rs, want)
		}
		return err
	})
	sc.Step(`^embed\.last does not say "([^"]+)"$`, func(s string) error {
		if _, what, ok := lastEmbedComplaint(dbPath()); ok && strings.Contains(what, s) {
			return fmt.Errorf("embed.last says %q", what)
		}
		return nil
	})
	sc.Step(`^the search route is "([^"]*)"$`, func(want string) error {
		var doc struct {
			Route string `json:"route"`
		}
		if json.Unmarshal([]byte(bw.last.out), &doc) != nil {
			doc.Route = "none"
		}
		if doc.Route != want {
			return fmt.Errorf("route %q, want %q\nstdout: %s\nstderr: %s", doc.Route, want, bw.last.out, bw.last.err)
		}
		return nil
	})
}
