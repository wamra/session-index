package main

import (
	"os"

	"time"

	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/store"
)

func catchUpSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the embedding server takes (\d+) seconds for every request$`, func(n int) error {
		jw.mu.Lock()
		jw.embedWait = time.Duration(n) * time.Second
		jw.mu.Unlock()
		return nil
	})
	swept := func(then func() error) error {
		if err := sweepStep(false); err != nil {
			return err
		}
		return then()
	}
	sc.Step(`^nothing is waiting in the archive$`, func() error {
		if err := sweepStep(true); err != nil {
			return err
		}
		if err := checkExit(bw.run("summarize"), 0); err != nil {
			return err
		}
		if err := checkExit(bw.run("embed"), 0); err != nil {
			return err
		}
		bw.oll.reset()
		return nil
	})
	sc.Step(`^the archive is swept and the embedding server is down$`, func() error {
		return swept(func() error { jw.mu.Lock(); jw.embedMode = "down"; jw.mu.Unlock(); return nil })
	})
	sc.Step(`^the archive is swept and the embedding server answers with not JSON$`, func() error {
		return swept(func() error { jw.mu.Lock(); jw.embedMode = "not JSON"; jw.mu.Unlock(); return nil })
	})
	sc.Step(`^the archive is swept and the summarizer is down$`, func() error {
		return swept(func() error { jw.mu.Lock(); jw.chatMode = "down"; jw.mu.Unlock(); return nil })
	})
	sc.Step(`^the archive is swept and the summarizer refuses$`, func() error {
		return swept(func() error { bw.mu.Lock(); bw.chatCode = 400; bw.mu.Unlock(); return nil })
	})
	sc.Step(`^the archive is swept and the transcript grew$`, func() error {
		return swept(func() error { return appendTo(transcriptPath(), wordLine(tsid, "pelican")+"\n") })
	})
	sc.Step(`^the archive is swept and an encrypt run was interrupted$`, func() error {
		return swept(func() error { return os.WriteFile(store.MarkerPath(dbPath()), nil, 0o600) })
	})
	sc.Step(`^the mark of the interrupted encrypt run is removed$`, func() error { return os.Remove(store.MarkerPath(dbPath())) })
	sc.Step(`^a sweep and an embed run at the same time$`, func() error {
		return atOnce(childArgs{args: []string{"sweep"}}, childArgs{args: []string{"embed"}})
	})
}
