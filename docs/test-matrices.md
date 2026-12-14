# Test matrices

Behaviour that depends on several conditions at once is tested as a declared
matrix: `internal/matrixtest` runs one subtest per combination, named
`combo:dim=level,...`, and each combination is checked against an expected
outcome written from the documentation, not taken from the code under test.
`scripts/coverage.sh` counts the combinations and the Gherkin scenarios that
passed and writes one document per matrix; the matrix sections below are
those documents, unedited. Regenerate this page after changing a matrix.

## Reusable steps

Tests are written as given / when / then steps shared by the matrices and the
table tests of a package.

- `cmd/session-index/cli_steps_test.go`: `givenArchive`, `givenConfig`, `givenTranscript`, `givenWorkSession`, `thenExit`, `thenNoArchive`, `thenStderrHas`, `thenStdoutHas`, `thenStdoutLacks`, `whenRun`, `whenRunWithInput`
- `cmd/session-index/cli_maint_steps_test.go`: `givenHealthyInstall`, `givenRows`, `givenSeedTranscript`, `thenArchiveCounts`
- `internal/usage/steps_test.go`: `givenArchive`, `givenFile`, `givenPricing`, `givenRecord`, `givenSession`, `givenUsage`, `thenUSD`, `whenLoaded`
- `internal/keys/matrix_test.go`: `givenEditedKeyFile`, `givenKeyDir`, `givenKeyFile`
- `internal/paths/matrix_test.go`: `givenTree`, `thenVisited`
- `internal/ingest/steps_test.go`: `givenAppended`, `givenFailingWrite`, `givenMissingTable`, `givenProfileTree`, `givenTranscript`, `thenCount`, `thenInBackoff`, `thenLossless`, `thenNotInBackoff`, `thenRows`, `whenIngested`, `whenIngestFails`, `whenSwept`
- `internal/restore/edge_test.go`: `givenAsset`
- `internal/restore/steps_test.go`: `givenArchivedProfile`, `givenOriginalsGone`, `thenMtime`, `thenPlaced`, `thenRefused`, `thenTreeHolds`
- `internal/store/steps_test.go`: `givenArchiveFile`, `givenBareArchive`, `givenClosedDB`, `givenKey`, `givenKeyDir`, `givenMarker`, `givenOpen`, `thenCount`, `thenErrHas`, `thenErrIs`, `thenFileState`, `thenNoLeftovers`, `thenSeedIntact`, `whenOpened`
- `internal/store/fault_driver_test.go`, `internal/store/fault_sweep_test.go`: a database driver that fails a chosen statement (`openFaulty`, `sqlFaults`), and the sweep that fails each statement of an operation in turn
- `internal/search/steps_test.go`: `givenEmbedder`, `givenIndex`, `thenChunkSet`, `thenChunksInOrder`, `thenRoute`, `whenSearch`
- `internal/provider/steps_test.go`: `givenBedrock`, `givenProvider`, `thenAttempts`, `thenErrorMentions`, `thenOneVector`, `thenSentWithPrefix`, `whenOperation`
- `internal/summarize/steps_test.go`: `givenParked`, `givenSummarizer`, `thenPending`, `thenSent`, `thenSummaryRow`, `whenRun`
- `internal/embed/steps_test.go`: `givenChunks`, `givenEmbedder`, `givenLockHeld`, `givenSentToday`, `thenChunks`, `thenSentToday`, `whenDrain`
- `bench/labeled_eval/main_test.go`: `givenArchive`, `thenLine`, `whenRun`

Gherkin steps: `cmd/session-index/cli_bdd_test.go` (features in `cmd/session-index/features_cli/`), next to the existing suites in `cmd/session-index/durability_bdd_test.go` and `internal/store/durability_bdd_test.go`.

## Matrices

### usage aggregate

Test: `TestAggregateMatrix`. Strategy: full factorial. Combinations run: 42 of 42 possible (42 after exclusions).

| Dimension | Levels |
|---|---|
| by | day, week, month, model, family, session, project, kind, agent, agent_id, skill, effort, profile, part |
| records | none, one, many |

Combinations:

- by=day,records=none
- by=day,records=one
- by=day,records=many
- by=week,records=none
- by=week,records=one
- by=week,records=many
- by=month,records=none
- by=month,records=one
- by=month,records=many
- by=model,records=none
- by=model,records=one
- by=model,records=many
- by=family,records=none
- by=family,records=one
- by=family,records=many
- by=session,records=none
- by=session,records=one
- by=session,records=many
- by=project,records=none
- by=project,records=one
- by=project,records=many
- by=kind,records=none
- by=kind,records=one
- by=kind,records=many
- by=agent,records=none
- by=agent,records=one
- by=agent,records=many
- by=agent_id,records=none
- by=agent_id,records=one
- by=agent_id,records=many
- by=skill,records=none
- by=skill,records=one
- by=skill,records=many
- by=effort,records=none
- by=effort,records=one
- by=effort,records=many
- by=profile,records=none
- by=profile,records=one
- by=profile,records=many
- by=part,records=none
- by=part,records=one
- by=part,records=many

### asset-fault

Test: `TestAssetFaultMatrix`. Strategy: full factorial. Combinations run: 25 of 25 possible (25 after exclusions).

| Dimension | Levels |
|---|---|
| kind | memory, plan, tool-result-binary, tool-result-text, other |
| fault | file-gone, insert:records, insert:sessions, insert:chunks, insert:summaries |

Combinations:

- kind=memory,fault=file-gone
- kind=memory,fault=insert:records
- kind=memory,fault=insert:sessions
- kind=memory,fault=insert:chunks
- kind=memory,fault=insert:summaries
- kind=plan,fault=file-gone
- kind=plan,fault=insert:records
- kind=plan,fault=insert:sessions
- kind=plan,fault=insert:chunks
- kind=plan,fault=insert:summaries
- kind=tool-result-binary,fault=file-gone
- kind=tool-result-binary,fault=insert:records
- kind=tool-result-binary,fault=insert:sessions
- kind=tool-result-binary,fault=insert:chunks
- kind=tool-result-binary,fault=insert:summaries
- kind=tool-result-text,fault=file-gone
- kind=tool-result-text,fault=insert:records
- kind=tool-result-text,fault=insert:sessions
- kind=tool-result-text,fault=insert:chunks
- kind=tool-result-text,fault=insert:summaries
- kind=other,fault=file-gone
- kind=other,fault=insert:records
- kind=other,fault=insert:sessions
- kind=other,fault=insert:chunks
- kind=other,fault=insert:summaries

### asset-sweep

Test: `TestAssetSweepMatrix`. Strategy: full factorial. Combinations run: 36 of 36 possible (36 after exclusions).

| Dimension | Levels |
|---|---|
| kind | memory, plan, tool-result-text, tool-result-binary, paste-cache, task, upload, file-history, other |
| since-last-sweep | new, unchanged, touched, edited |

Combinations:

- kind=memory,since-last-sweep=new
- kind=memory,since-last-sweep=unchanged
- kind=memory,since-last-sweep=touched
- kind=memory,since-last-sweep=edited
- kind=plan,since-last-sweep=new
- kind=plan,since-last-sweep=unchanged
- kind=plan,since-last-sweep=touched
- kind=plan,since-last-sweep=edited
- kind=tool-result-text,since-last-sweep=new
- kind=tool-result-text,since-last-sweep=unchanged
- kind=tool-result-text,since-last-sweep=touched
- kind=tool-result-text,since-last-sweep=edited
- kind=tool-result-binary,since-last-sweep=new
- kind=tool-result-binary,since-last-sweep=unchanged
- kind=tool-result-binary,since-last-sweep=touched
- kind=tool-result-binary,since-last-sweep=edited
- kind=paste-cache,since-last-sweep=new
- kind=paste-cache,since-last-sweep=unchanged
- kind=paste-cache,since-last-sweep=touched
- kind=paste-cache,since-last-sweep=edited
- kind=task,since-last-sweep=new
- kind=task,since-last-sweep=unchanged
- kind=task,since-last-sweep=touched
- kind=task,since-last-sweep=edited
- kind=upload,since-last-sweep=new
- kind=upload,since-last-sweep=unchanged
- kind=upload,since-last-sweep=touched
- kind=upload,since-last-sweep=edited
- kind=file-history,since-last-sweep=new
- kind=file-history,since-last-sweep=unchanged
- kind=file-history,since-last-sweep=touched
- kind=file-history,since-last-sweep=edited
- kind=other,since-last-sweep=new
- kind=other,since-last-sweep=unchanged
- kind=other,since-last-sweep=touched
- kind=other,since-last-sweep=edited

### usage backfill

Test: `TestBackfillMatrix`. Strategy: full factorial. Combinations run: 10 of 12 possible (10 after exclusions).

| Dimension | Levels |
|---|---|
| watermark | absent, zero, at-last-line |
| full | no, yes |
| history | none, some |

| Excluded | Combinations removed |
|---|---|
| an archive without lines has no last line for the watermark to stand at | 2 |

Combinations:

- watermark=absent,full=no,history=none
- watermark=absent,full=no,history=some
- watermark=absent,full=yes,history=none
- watermark=absent,full=yes,history=some
- watermark=zero,full=no,history=none
- watermark=zero,full=no,history=some
- watermark=zero,full=yes,history=none
- watermark=zero,full=yes,history=some
- watermark=at-last-line,full=no,history=some
- watermark=at-last-line,full=yes,history=some

### cli-config-set

Test: `TestCLIConfigSetMatrix`. Strategy: full factorial. Combinations run: 30 of 36 possible (30 after exclusions).

| Dimension | Levels |
|---|---|
| key | string, bool, int, list |
| value | valid, empty, invalid |
| file | missing, present, not-json |

| Excluded | Combinations removed |
|---|---|
| every text is a valid string and a valid list of paths: these keys have no invalid value | 6 |

Combinations:

- key=string,value=valid,file=missing
- key=string,value=valid,file=present
- key=string,value=valid,file=not-json
- key=string,value=empty,file=missing
- key=string,value=empty,file=present
- key=string,value=empty,file=not-json
- key=bool,value=valid,file=missing
- key=bool,value=valid,file=present
- key=bool,value=valid,file=not-json
- key=bool,value=empty,file=missing
- key=bool,value=empty,file=present
- key=bool,value=empty,file=not-json
- key=bool,value=invalid,file=missing
- key=bool,value=invalid,file=present
- key=bool,value=invalid,file=not-json
- key=int,value=valid,file=missing
- key=int,value=valid,file=present
- key=int,value=valid,file=not-json
- key=int,value=empty,file=missing
- key=int,value=empty,file=present
- key=int,value=empty,file=not-json
- key=int,value=invalid,file=missing
- key=int,value=invalid,file=present
- key=int,value=invalid,file=not-json
- key=list,value=valid,file=missing
- key=list,value=valid,file=present
- key=list,value=valid,file=not-json
- key=list,value=empty,file=missing
- key=list,value=empty,file=present
- key=list,value=empty,file=not-json

### cli-read-commands

Test: `TestCLIReadCommandMatrix`. Strategy: full factorial. Combinations run: 60 of 72 possible (60 after exclusions).

| Dimension | Levels |
|---|---|
| command | search, show, files, stats, usage, usage-prices |
| format | text, json |
| archive | absent, empty, populated |
| flags | valid, unknown |

| Excluded | Combinations removed |
|---|---|
| show and stats have no --json flag (see their help lines in main.go) | 12 |

Combinations:

- command=search,format=text,archive=absent,flags=valid
- command=search,format=text,archive=absent,flags=unknown
- command=search,format=text,archive=empty,flags=valid
- command=search,format=text,archive=empty,flags=unknown
- command=search,format=text,archive=populated,flags=valid
- command=search,format=text,archive=populated,flags=unknown
- command=search,format=json,archive=absent,flags=valid
- command=search,format=json,archive=absent,flags=unknown
- command=search,format=json,archive=empty,flags=valid
- command=search,format=json,archive=empty,flags=unknown
- command=search,format=json,archive=populated,flags=valid
- command=search,format=json,archive=populated,flags=unknown
- command=show,format=text,archive=absent,flags=valid
- command=show,format=text,archive=absent,flags=unknown
- command=show,format=text,archive=empty,flags=valid
- command=show,format=text,archive=empty,flags=unknown
- command=show,format=text,archive=populated,flags=valid
- command=show,format=text,archive=populated,flags=unknown
- command=files,format=text,archive=absent,flags=valid
- command=files,format=text,archive=absent,flags=unknown
- command=files,format=text,archive=empty,flags=valid
- command=files,format=text,archive=empty,flags=unknown
- command=files,format=text,archive=populated,flags=valid
- command=files,format=text,archive=populated,flags=unknown
- command=files,format=json,archive=absent,flags=valid
- command=files,format=json,archive=absent,flags=unknown
- command=files,format=json,archive=empty,flags=valid
- command=files,format=json,archive=empty,flags=unknown
- command=files,format=json,archive=populated,flags=valid
- command=files,format=json,archive=populated,flags=unknown
- command=stats,format=text,archive=absent,flags=valid
- command=stats,format=text,archive=absent,flags=unknown
- command=stats,format=text,archive=empty,flags=valid
- command=stats,format=text,archive=empty,flags=unknown
- command=stats,format=text,archive=populated,flags=valid
- command=stats,format=text,archive=populated,flags=unknown
- command=usage,format=text,archive=absent,flags=valid
- command=usage,format=text,archive=absent,flags=unknown
- command=usage,format=text,archive=empty,flags=valid
- command=usage,format=text,archive=empty,flags=unknown
- command=usage,format=text,archive=populated,flags=valid
- command=usage,format=text,archive=populated,flags=unknown
- command=usage,format=json,archive=absent,flags=valid
- command=usage,format=json,archive=absent,flags=unknown
- command=usage,format=json,archive=empty,flags=valid
- command=usage,format=json,archive=empty,flags=unknown
- command=usage,format=json,archive=populated,flags=valid
- command=usage,format=json,archive=populated,flags=unknown
- command=usage-prices,format=text,archive=absent,flags=valid
- command=usage-prices,format=text,archive=absent,flags=unknown
- command=usage-prices,format=text,archive=empty,flags=valid
- command=usage-prices,format=text,archive=empty,flags=unknown
- command=usage-prices,format=text,archive=populated,flags=valid
- command=usage-prices,format=text,archive=populated,flags=unknown
- command=usage-prices,format=json,archive=absent,flags=valid
- command=usage-prices,format=json,archive=absent,flags=unknown
- command=usage-prices,format=json,archive=empty,flags=valid
- command=usage-prices,format=json,archive=empty,flags=unknown
- command=usage-prices,format=json,archive=populated,flags=valid
- command=usage-prices,format=json,archive=populated,flags=unknown

### asset classification

Test: `TestClassifyAssetMatrix`. Strategy: full factorial. Combinations run: 36 of 36 possible (36 after exclusions).

| Dimension | Levels |
|---|---|
| place | outside-root, in-root, in-project, memory, below-memory, in-session, tool-results, workflows, wf-folder |
| name | notes.md, agent.meta.json, out.txt, log.jsonl |

Combinations:

- place=outside-root,name=notes.md
- place=outside-root,name=agent.meta.json
- place=outside-root,name=out.txt
- place=outside-root,name=log.jsonl
- place=in-root,name=notes.md
- place=in-root,name=agent.meta.json
- place=in-root,name=out.txt
- place=in-root,name=log.jsonl
- place=in-project,name=notes.md
- place=in-project,name=agent.meta.json
- place=in-project,name=out.txt
- place=in-project,name=log.jsonl
- place=memory,name=notes.md
- place=memory,name=agent.meta.json
- place=memory,name=out.txt
- place=memory,name=log.jsonl
- place=below-memory,name=notes.md
- place=below-memory,name=agent.meta.json
- place=below-memory,name=out.txt
- place=below-memory,name=log.jsonl
- place=in-session,name=notes.md
- place=in-session,name=agent.meta.json
- place=in-session,name=out.txt
- place=in-session,name=log.jsonl
- place=tool-results,name=notes.md
- place=tool-results,name=agent.meta.json
- place=tool-results,name=out.txt
- place=tool-results,name=log.jsonl
- place=workflows,name=notes.md
- place=workflows,name=agent.meta.json
- place=workflows,name=out.txt
- place=workflows,name=log.jsonl
- place=wf-folder,name=notes.md
- place=wf-folder,name=agent.meta.json
- place=wf-folder,name=out.txt
- place=wf-folder,name=log.jsonl

### encrypt or decrypt an archive

Test: `TestConvertMatrix`. Strategy: full factorial. Combinations run: 42 of 72 possible (42 after exclusions).

| Dimension | Levels |
|---|---|
| direction | encrypt, decrypt |
| start | plain, encrypted, absent |
| key | own, other |
| content | bare, populated |
| leftover | none, stale-copy, moved-away |

| Excluded | Combinations removed |
|---|---|
| Encrypt is given the key to encrypt with; there is no earlier key that it could fail to match | 18 |
| an archive that is not there has no content | 9 |
| moved-away is an archive that an interrupted run renamed to its backup name, so there is an archive | 3 |

Combinations:

- direction=encrypt,start=plain,key=own,content=bare,leftover=none
- direction=encrypt,start=plain,key=own,content=bare,leftover=stale-copy
- direction=encrypt,start=plain,key=own,content=bare,leftover=moved-away
- direction=encrypt,start=plain,key=own,content=populated,leftover=none
- direction=encrypt,start=plain,key=own,content=populated,leftover=stale-copy
- direction=encrypt,start=plain,key=own,content=populated,leftover=moved-away
- direction=encrypt,start=encrypted,key=own,content=bare,leftover=none
- direction=encrypt,start=encrypted,key=own,content=bare,leftover=stale-copy
- direction=encrypt,start=encrypted,key=own,content=bare,leftover=moved-away
- direction=encrypt,start=encrypted,key=own,content=populated,leftover=none
- direction=encrypt,start=encrypted,key=own,content=populated,leftover=stale-copy
- direction=encrypt,start=encrypted,key=own,content=populated,leftover=moved-away
- direction=encrypt,start=absent,key=own,content=bare,leftover=none
- direction=encrypt,start=absent,key=own,content=bare,leftover=stale-copy
- direction=decrypt,start=plain,key=own,content=bare,leftover=none
- direction=decrypt,start=plain,key=own,content=bare,leftover=stale-copy
- direction=decrypt,start=plain,key=own,content=bare,leftover=moved-away
- direction=decrypt,start=plain,key=own,content=populated,leftover=none
- direction=decrypt,start=plain,key=own,content=populated,leftover=stale-copy
- direction=decrypt,start=plain,key=own,content=populated,leftover=moved-away
- direction=decrypt,start=plain,key=other,content=bare,leftover=none
- direction=decrypt,start=plain,key=other,content=bare,leftover=stale-copy
- direction=decrypt,start=plain,key=other,content=bare,leftover=moved-away
- direction=decrypt,start=plain,key=other,content=populated,leftover=none
- direction=decrypt,start=plain,key=other,content=populated,leftover=stale-copy
- direction=decrypt,start=plain,key=other,content=populated,leftover=moved-away
- direction=decrypt,start=encrypted,key=own,content=bare,leftover=none
- direction=decrypt,start=encrypted,key=own,content=bare,leftover=stale-copy
- direction=decrypt,start=encrypted,key=own,content=bare,leftover=moved-away
- direction=decrypt,start=encrypted,key=own,content=populated,leftover=none
- direction=decrypt,start=encrypted,key=own,content=populated,leftover=stale-copy
- direction=decrypt,start=encrypted,key=own,content=populated,leftover=moved-away
- direction=decrypt,start=encrypted,key=other,content=bare,leftover=none
- direction=decrypt,start=encrypted,key=other,content=bare,leftover=stale-copy
- direction=decrypt,start=encrypted,key=other,content=bare,leftover=moved-away
- direction=decrypt,start=encrypted,key=other,content=populated,leftover=none
- direction=decrypt,start=encrypted,key=other,content=populated,leftover=stale-copy
- direction=decrypt,start=encrypted,key=other,content=populated,leftover=moved-away
- direction=decrypt,start=absent,key=own,content=bare,leftover=none
- direction=decrypt,start=absent,key=own,content=bare,leftover=stale-copy
- direction=decrypt,start=absent,key=other,content=bare,leftover=none
- direction=decrypt,start=absent,key=other,content=bare,leftover=stale-copy

### usage cost

Test: `TestCostMatrix`. Strategy: full factorial. Combinations run: 120 of 120 possible (120 after exclusions).

| Dimension | Levels |
|---|---|
| model | opus-5-5, haiku-5-5, sonnet-4-5, unknown-claude, local |
| prompt | small, over-100k |
| speed | standard, fast |
| geo | global, us |
| override | none, partial, full |

Combinations:

- model=opus-5-5,prompt=small,speed=standard,geo=global,override=none
- model=opus-5-5,prompt=small,speed=standard,geo=global,override=partial
- model=opus-5-5,prompt=small,speed=standard,geo=global,override=full
- model=opus-5-5,prompt=small,speed=standard,geo=us,override=none
- model=opus-5-5,prompt=small,speed=standard,geo=us,override=partial
- model=opus-5-5,prompt=small,speed=standard,geo=us,override=full
- model=opus-5-5,prompt=small,speed=fast,geo=global,override=none
- model=opus-5-5,prompt=small,speed=fast,geo=global,override=partial
- model=opus-5-5,prompt=small,speed=fast,geo=global,override=full
- model=opus-5-5,prompt=small,speed=fast,geo=us,override=none
- model=opus-5-5,prompt=small,speed=fast,geo=us,override=partial
- model=opus-5-5,prompt=small,speed=fast,geo=us,override=full
- model=opus-5-5,prompt=over-100k,speed=standard,geo=global,override=none
- model=opus-5-5,prompt=over-100k,speed=standard,geo=global,override=partial
- model=opus-5-5,prompt=over-100k,speed=standard,geo=global,override=full
- model=opus-5-5,prompt=over-100k,speed=standard,geo=us,override=none
- model=opus-5-5,prompt=over-100k,speed=standard,geo=us,override=partial
- model=opus-5-5,prompt=over-100k,speed=standard,geo=us,override=full
- model=opus-5-5,prompt=over-100k,speed=fast,geo=global,override=none
- model=opus-5-5,prompt=over-100k,speed=fast,geo=global,override=partial
- model=opus-5-5,prompt=over-100k,speed=fast,geo=global,override=full
- model=opus-5-5,prompt=over-100k,speed=fast,geo=us,override=none
- model=opus-5-5,prompt=over-100k,speed=fast,geo=us,override=partial
- model=opus-5-5,prompt=over-100k,speed=fast,geo=us,override=full
- model=haiku-5-5,prompt=small,speed=standard,geo=global,override=none
- model=haiku-5-5,prompt=small,speed=standard,geo=global,override=partial
- model=haiku-5-5,prompt=small,speed=standard,geo=global,override=full
- model=haiku-5-5,prompt=small,speed=standard,geo=us,override=none
- model=haiku-5-5,prompt=small,speed=standard,geo=us,override=partial
- model=haiku-5-5,prompt=small,speed=standard,geo=us,override=full
- model=haiku-5-5,prompt=small,speed=fast,geo=global,override=none
- model=haiku-5-5,prompt=small,speed=fast,geo=global,override=partial
- model=haiku-5-5,prompt=small,speed=fast,geo=global,override=full
- model=haiku-5-5,prompt=small,speed=fast,geo=us,override=none
- model=haiku-5-5,prompt=small,speed=fast,geo=us,override=partial
- model=haiku-5-5,prompt=small,speed=fast,geo=us,override=full
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=global,override=none
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=global,override=partial
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=global,override=full
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=us,override=none
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=us,override=partial
- model=haiku-5-5,prompt=over-100k,speed=standard,geo=us,override=full
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=global,override=none
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=global,override=partial
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=global,override=full
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=us,override=none
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=us,override=partial
- model=haiku-5-5,prompt=over-100k,speed=fast,geo=us,override=full
- model=sonnet-4-5,prompt=small,speed=standard,geo=global,override=none
- model=sonnet-4-5,prompt=small,speed=standard,geo=global,override=partial
- model=sonnet-4-5,prompt=small,speed=standard,geo=global,override=full
- model=sonnet-4-5,prompt=small,speed=standard,geo=us,override=none
- model=sonnet-4-5,prompt=small,speed=standard,geo=us,override=partial
- model=sonnet-4-5,prompt=small,speed=standard,geo=us,override=full
- model=sonnet-4-5,prompt=small,speed=fast,geo=global,override=none
- model=sonnet-4-5,prompt=small,speed=fast,geo=global,override=partial
- model=sonnet-4-5,prompt=small,speed=fast,geo=global,override=full
- model=sonnet-4-5,prompt=small,speed=fast,geo=us,override=none
- model=sonnet-4-5,prompt=small,speed=fast,geo=us,override=partial
- model=sonnet-4-5,prompt=small,speed=fast,geo=us,override=full
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=global,override=none
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=global,override=partial
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=global,override=full
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=us,override=none
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=us,override=partial
- model=sonnet-4-5,prompt=over-100k,speed=standard,geo=us,override=full
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=global,override=none
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=global,override=partial
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=global,override=full
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=us,override=none
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=us,override=partial
- model=sonnet-4-5,prompt=over-100k,speed=fast,geo=us,override=full
- model=unknown-claude,prompt=small,speed=standard,geo=global,override=none
- model=unknown-claude,prompt=small,speed=standard,geo=global,override=partial
- model=unknown-claude,prompt=small,speed=standard,geo=global,override=full
- model=unknown-claude,prompt=small,speed=standard,geo=us,override=none
- model=unknown-claude,prompt=small,speed=standard,geo=us,override=partial
- model=unknown-claude,prompt=small,speed=standard,geo=us,override=full
- model=unknown-claude,prompt=small,speed=fast,geo=global,override=none
- model=unknown-claude,prompt=small,speed=fast,geo=global,override=partial
- model=unknown-claude,prompt=small,speed=fast,geo=global,override=full
- model=unknown-claude,prompt=small,speed=fast,geo=us,override=none
- model=unknown-claude,prompt=small,speed=fast,geo=us,override=partial
- model=unknown-claude,prompt=small,speed=fast,geo=us,override=full
- model=unknown-claude,prompt=over-100k,speed=standard,geo=global,override=none
- model=unknown-claude,prompt=over-100k,speed=standard,geo=global,override=partial
- model=unknown-claude,prompt=over-100k,speed=standard,geo=global,override=full
- model=unknown-claude,prompt=over-100k,speed=standard,geo=us,override=none
- model=unknown-claude,prompt=over-100k,speed=standard,geo=us,override=partial
- model=unknown-claude,prompt=over-100k,speed=standard,geo=us,override=full
- model=unknown-claude,prompt=over-100k,speed=fast,geo=global,override=none
- model=unknown-claude,prompt=over-100k,speed=fast,geo=global,override=partial
- model=unknown-claude,prompt=over-100k,speed=fast,geo=global,override=full
- model=unknown-claude,prompt=over-100k,speed=fast,geo=us,override=none
- model=unknown-claude,prompt=over-100k,speed=fast,geo=us,override=partial
- model=unknown-claude,prompt=over-100k,speed=fast,geo=us,override=full
- model=local,prompt=small,speed=standard,geo=global,override=none
- model=local,prompt=small,speed=standard,geo=global,override=partial
- model=local,prompt=small,speed=standard,geo=global,override=full
- model=local,prompt=small,speed=standard,geo=us,override=none
- model=local,prompt=small,speed=standard,geo=us,override=partial
- model=local,prompt=small,speed=standard,geo=us,override=full
- model=local,prompt=small,speed=fast,geo=global,override=none
- model=local,prompt=small,speed=fast,geo=global,override=partial
- model=local,prompt=small,speed=fast,geo=global,override=full
- model=local,prompt=small,speed=fast,geo=us,override=none
- model=local,prompt=small,speed=fast,geo=us,override=partial
- model=local,prompt=small,speed=fast,geo=us,override=full
- model=local,prompt=over-100k,speed=standard,geo=global,override=none
- model=local,prompt=over-100k,speed=standard,geo=global,override=partial
- model=local,prompt=over-100k,speed=standard,geo=global,override=full
- model=local,prompt=over-100k,speed=standard,geo=us,override=none
- model=local,prompt=over-100k,speed=standard,geo=us,override=partial
- model=local,prompt=over-100k,speed=standard,geo=us,override=full
- model=local,prompt=over-100k,speed=fast,geo=global,override=none
- model=local,prompt=over-100k,speed=fast,geo=global,override=partial
- model=local,prompt=over-100k,speed=fast,geo=global,override=full
- model=local,prompt=over-100k,speed=fast,geo=us,override=none
- model=local,prompt=over-100k,speed=fast,geo=us,override=partial
- model=local,prompt=over-100k,speed=fast,geo=us,override=full

### default archive location

Test: `TestDefaultArchiveMatrix`. Strategy: full factorial. Combinations run: 16 of 16 possible (16 after exclusions).

| Dimension | Levels |
|---|---|
| index-folder | none, db, sqlite, both |
| cache-folder | none, db, sqlite, both |

Combinations:

- index-folder=none,cache-folder=none
- index-folder=none,cache-folder=db
- index-folder=none,cache-folder=sqlite
- index-folder=none,cache-folder=both
- index-folder=db,cache-folder=none
- index-folder=db,cache-folder=db
- index-folder=db,cache-folder=sqlite
- index-folder=db,cache-folder=both
- index-folder=sqlite,cache-folder=none
- index-folder=sqlite,cache-folder=db
- index-folder=sqlite,cache-folder=sqlite
- index-folder=sqlite,cache-folder=both
- index-folder=both,cache-folder=none
- index-folder=both,cache-folder=db
- index-folder=both,cache-folder=sqlite
- index-folder=both,cache-folder=both

### embed drain

Test: `TestDrainMatrix`. Strategy: full factorial. Combinations run: 48 of 48 possible (48 after exclusions).

| Dimension | Levels |
|---|---|
| pending | none, one, several |
| embedder | ok, down, rejects one, wrong dimension |
| lock | free, held |
| daily cap | none, used up |

Combinations:

- pending=none,embedder=ok,lock=free,daily cap=none
- pending=none,embedder=ok,lock=free,daily cap=used up
- pending=none,embedder=ok,lock=held,daily cap=none
- pending=none,embedder=ok,lock=held,daily cap=used up
- pending=none,embedder=down,lock=free,daily cap=none
- pending=none,embedder=down,lock=free,daily cap=used up
- pending=none,embedder=down,lock=held,daily cap=none
- pending=none,embedder=down,lock=held,daily cap=used up
- pending=none,embedder=rejects one,lock=free,daily cap=none
- pending=none,embedder=rejects one,lock=free,daily cap=used up
- pending=none,embedder=rejects one,lock=held,daily cap=none
- pending=none,embedder=rejects one,lock=held,daily cap=used up
- pending=none,embedder=wrong dimension,lock=free,daily cap=none
- pending=none,embedder=wrong dimension,lock=free,daily cap=used up
- pending=none,embedder=wrong dimension,lock=held,daily cap=none
- pending=none,embedder=wrong dimension,lock=held,daily cap=used up
- pending=one,embedder=ok,lock=free,daily cap=none
- pending=one,embedder=ok,lock=free,daily cap=used up
- pending=one,embedder=ok,lock=held,daily cap=none
- pending=one,embedder=ok,lock=held,daily cap=used up
- pending=one,embedder=down,lock=free,daily cap=none
- pending=one,embedder=down,lock=free,daily cap=used up
- pending=one,embedder=down,lock=held,daily cap=none
- pending=one,embedder=down,lock=held,daily cap=used up
- pending=one,embedder=rejects one,lock=free,daily cap=none
- pending=one,embedder=rejects one,lock=free,daily cap=used up
- pending=one,embedder=rejects one,lock=held,daily cap=none
- pending=one,embedder=rejects one,lock=held,daily cap=used up
- pending=one,embedder=wrong dimension,lock=free,daily cap=none
- pending=one,embedder=wrong dimension,lock=free,daily cap=used up
- pending=one,embedder=wrong dimension,lock=held,daily cap=none
- pending=one,embedder=wrong dimension,lock=held,daily cap=used up
- pending=several,embedder=ok,lock=free,daily cap=none
- pending=several,embedder=ok,lock=free,daily cap=used up
- pending=several,embedder=ok,lock=held,daily cap=none
- pending=several,embedder=ok,lock=held,daily cap=used up
- pending=several,embedder=down,lock=free,daily cap=none
- pending=several,embedder=down,lock=free,daily cap=used up
- pending=several,embedder=down,lock=held,daily cap=none
- pending=several,embedder=down,lock=held,daily cap=used up
- pending=several,embedder=rejects one,lock=free,daily cap=none
- pending=several,embedder=rejects one,lock=free,daily cap=used up
- pending=several,embedder=rejects one,lock=held,daily cap=none
- pending=several,embedder=rejects one,lock=held,daily cap=used up
- pending=several,embedder=wrong dimension,lock=free,daily cap=none
- pending=several,embedder=wrong dimension,lock=free,daily cap=used up
- pending=several,embedder=wrong dimension,lock=held,daily cap=none
- pending=several,embedder=wrong dimension,lock=held,daily cap=used up

### encryption commands

Test: `TestEncryptionCommandMatrix`. Strategy: full factorial. Combinations run: 56 of 64 possible (56 after exclusions).

| Dimension | Levels |
|---|---|
| command | encrypt, decrypt, unlock, lock |
| archive | absent, plain, encrypted-locked, encrypted-unlocked |
| passphrase | right, wrong, too-short, missing |

| Excluded | Combinations removed |
|---|---|
| an absent or plaintext archive has no key file yet, so no passphrase can be the wrong one | 8 |

Combinations:

- command=encrypt,archive=absent,passphrase=right
- command=encrypt,archive=absent,passphrase=too-short
- command=encrypt,archive=absent,passphrase=missing
- command=encrypt,archive=plain,passphrase=right
- command=encrypt,archive=plain,passphrase=too-short
- command=encrypt,archive=plain,passphrase=missing
- command=encrypt,archive=encrypted-locked,passphrase=right
- command=encrypt,archive=encrypted-locked,passphrase=wrong
- command=encrypt,archive=encrypted-locked,passphrase=too-short
- command=encrypt,archive=encrypted-locked,passphrase=missing
- command=encrypt,archive=encrypted-unlocked,passphrase=right
- command=encrypt,archive=encrypted-unlocked,passphrase=wrong
- command=encrypt,archive=encrypted-unlocked,passphrase=too-short
- command=encrypt,archive=encrypted-unlocked,passphrase=missing
- command=decrypt,archive=absent,passphrase=right
- command=decrypt,archive=absent,passphrase=too-short
- command=decrypt,archive=absent,passphrase=missing
- command=decrypt,archive=plain,passphrase=right
- command=decrypt,archive=plain,passphrase=too-short
- command=decrypt,archive=plain,passphrase=missing
- command=decrypt,archive=encrypted-locked,passphrase=right
- command=decrypt,archive=encrypted-locked,passphrase=wrong
- command=decrypt,archive=encrypted-locked,passphrase=too-short
- command=decrypt,archive=encrypted-locked,passphrase=missing
- command=decrypt,archive=encrypted-unlocked,passphrase=right
- command=decrypt,archive=encrypted-unlocked,passphrase=wrong
- command=decrypt,archive=encrypted-unlocked,passphrase=too-short
- command=decrypt,archive=encrypted-unlocked,passphrase=missing
- command=unlock,archive=absent,passphrase=right
- command=unlock,archive=absent,passphrase=too-short
- command=unlock,archive=absent,passphrase=missing
- command=unlock,archive=plain,passphrase=right
- command=unlock,archive=plain,passphrase=too-short
- command=unlock,archive=plain,passphrase=missing
- command=unlock,archive=encrypted-locked,passphrase=right
- command=unlock,archive=encrypted-locked,passphrase=wrong
- command=unlock,archive=encrypted-locked,passphrase=too-short
- command=unlock,archive=encrypted-locked,passphrase=missing
- command=unlock,archive=encrypted-unlocked,passphrase=right
- command=unlock,archive=encrypted-unlocked,passphrase=wrong
- command=unlock,archive=encrypted-unlocked,passphrase=too-short
- command=unlock,archive=encrypted-unlocked,passphrase=missing
- command=lock,archive=absent,passphrase=right
- command=lock,archive=absent,passphrase=too-short
- command=lock,archive=absent,passphrase=missing
- command=lock,archive=plain,passphrase=right
- command=lock,archive=plain,passphrase=too-short
- command=lock,archive=plain,passphrase=missing
- command=lock,archive=encrypted-locked,passphrase=right
- command=lock,archive=encrypted-locked,passphrase=wrong
- command=lock,archive=encrypted-locked,passphrase=too-short
- command=lock,archive=encrypted-locked,passphrase=missing
- command=lock,archive=encrypted-unlocked,passphrase=right
- command=lock,archive=encrypted-unlocked,passphrase=wrong
- command=lock,archive=encrypted-unlocked,passphrase=too-short
- command=lock,archive=encrypted-unlocked,passphrase=missing

### full-text index maintenance

Test: `TestFTSMatrix`. Strategy: full factorial. Combinations run: 12 of 12 possible (12 after exclusions).

| Dimension | Levels |
|---|---|
| table | tool_fts, chunk_fts |
| text | clean, nul |
| operation | delete, clear, rebuild |

Combinations:

- table=tool_fts,text=clean,operation=delete
- table=tool_fts,text=clean,operation=clear
- table=tool_fts,text=clean,operation=rebuild
- table=tool_fts,text=nul,operation=delete
- table=tool_fts,text=nul,operation=clear
- table=tool_fts,text=nul,operation=rebuild
- table=chunk_fts,text=clean,operation=delete
- table=chunk_fts,text=clean,operation=clear
- table=chunk_fts,text=clean,operation=rebuild
- table=chunk_fts,text=nul,operation=delete
- table=chunk_fts,text=nul,operation=clear
- table=chunk_fts,text=nul,operation=rebuild

### ingest-fault

Test: `TestIngestFaultMatrix`. Strategy: full factorial. Combinations run: 32 of 42 possible (32 after exclusions).

| Dimension | Levels |
|---|---|
| failing-write | insert:records, insert:messages, insert:chunks, insert:file_changes, insert:tool_outputs, insert:usage, insert:sessions, update:files, delete:messages, delete:chunks, delete:file_changes, update:records, missing:records, missing:messages |
| archived-before | nothing, an-earlier-part, a-version-since-rewritten |

| Excluded | Combinations removed |
|---|---|
| the session row exists once the file was ingested, and an existing row is updated, not inserted, so an insert fault on sessions cannot fire | 2 |
| only the ingest of a rewritten file deletes derived rows and marks records superseded | 8 |

Combinations:

- failing-write=insert:records,archived-before=nothing
- failing-write=insert:records,archived-before=an-earlier-part
- failing-write=insert:records,archived-before=a-version-since-rewritten
- failing-write=insert:messages,archived-before=nothing
- failing-write=insert:messages,archived-before=an-earlier-part
- failing-write=insert:messages,archived-before=a-version-since-rewritten
- failing-write=insert:chunks,archived-before=nothing
- failing-write=insert:chunks,archived-before=an-earlier-part
- failing-write=insert:chunks,archived-before=a-version-since-rewritten
- failing-write=insert:file_changes,archived-before=nothing
- failing-write=insert:file_changes,archived-before=an-earlier-part
- failing-write=insert:file_changes,archived-before=a-version-since-rewritten
- failing-write=insert:tool_outputs,archived-before=nothing
- failing-write=insert:tool_outputs,archived-before=an-earlier-part
- failing-write=insert:tool_outputs,archived-before=a-version-since-rewritten
- failing-write=insert:usage,archived-before=nothing
- failing-write=insert:usage,archived-before=an-earlier-part
- failing-write=insert:usage,archived-before=a-version-since-rewritten
- failing-write=insert:sessions,archived-before=nothing
- failing-write=update:files,archived-before=nothing
- failing-write=update:files,archived-before=an-earlier-part
- failing-write=update:files,archived-before=a-version-since-rewritten
- failing-write=delete:messages,archived-before=a-version-since-rewritten
- failing-write=delete:chunks,archived-before=a-version-since-rewritten
- failing-write=delete:file_changes,archived-before=a-version-since-rewritten
- failing-write=update:records,archived-before=a-version-since-rewritten
- failing-write=missing:records,archived-before=nothing
- failing-write=missing:records,archived-before=an-earlier-part
- failing-write=missing:records,archived-before=a-version-since-rewritten
- failing-write=missing:messages,archived-before=nothing
- failing-write=missing:messages,archived-before=an-earlier-part
- failing-write=missing:messages,archived-before=a-version-since-rewritten

### ingest-line

Test: `TestIngestLineMatrix`. Strategy: pairwise. Combinations run: 56 of 168 possible (168 after exclusions).

| Dimension | Levels |
|---|---|
| line | user-text, assistant-text, assistant-tool-use, tool-result, compact-summary, injected, recap, custom-title, ai-title, tool-result-empty, user-without-role, progress-with-message, blank, malformed |
| shape | main, subagent, workflow |
| pass | first, again-unchanged, after-append, after-rewrite |

Combinations:

- line=user-text,shape=main,pass=first
- line=user-text,shape=subagent,pass=again-unchanged
- line=user-text,shape=workflow,pass=after-append
- line=assistant-text,shape=main,pass=again-unchanged
- line=assistant-text,shape=subagent,pass=first
- line=assistant-text,shape=workflow,pass=after-rewrite
- line=assistant-tool-use,shape=main,pass=after-append
- line=assistant-tool-use,shape=subagent,pass=after-rewrite
- line=assistant-tool-use,shape=workflow,pass=first
- line=tool-result,shape=main,pass=after-rewrite
- line=tool-result,shape=subagent,pass=after-append
- line=tool-result,shape=workflow,pass=again-unchanged
- line=compact-summary,shape=main,pass=first
- line=compact-summary,shape=subagent,pass=again-unchanged
- line=compact-summary,shape=workflow,pass=after-append
- line=injected,shape=main,pass=first
- line=injected,shape=subagent,pass=again-unchanged
- line=injected,shape=workflow,pass=after-append
- line=recap,shape=main,pass=first
- line=recap,shape=subagent,pass=again-unchanged
- line=recap,shape=workflow,pass=after-append
- line=custom-title,shape=main,pass=first
- line=custom-title,shape=subagent,pass=again-unchanged
- line=custom-title,shape=workflow,pass=after-append
- line=ai-title,shape=main,pass=first
- line=ai-title,shape=subagent,pass=again-unchanged
- line=ai-title,shape=workflow,pass=after-append
- line=tool-result-empty,shape=main,pass=first
- line=tool-result-empty,shape=subagent,pass=again-unchanged
- line=tool-result-empty,shape=workflow,pass=after-append
- line=user-without-role,shape=main,pass=first
- line=user-without-role,shape=subagent,pass=again-unchanged
- line=user-without-role,shape=workflow,pass=after-append
- line=progress-with-message,shape=main,pass=first
- line=progress-with-message,shape=subagent,pass=again-unchanged
- line=progress-with-message,shape=workflow,pass=after-append
- line=blank,shape=main,pass=first
- line=blank,shape=subagent,pass=again-unchanged
- line=blank,shape=workflow,pass=after-append
- line=malformed,shape=main,pass=first
- line=malformed,shape=subagent,pass=again-unchanged
- line=malformed,shape=workflow,pass=after-append
- line=user-text,shape=main,pass=after-rewrite
- line=assistant-text,shape=main,pass=after-append
- line=assistant-tool-use,shape=main,pass=again-unchanged
- line=tool-result,shape=main,pass=first
- line=compact-summary,shape=main,pass=after-rewrite
- line=injected,shape=main,pass=after-rewrite
- line=recap,shape=main,pass=after-rewrite
- line=custom-title,shape=main,pass=after-rewrite
- line=ai-title,shape=main,pass=after-rewrite
- line=tool-result-empty,shape=main,pass=after-rewrite
- line=user-without-role,shape=main,pass=after-rewrite
- line=progress-with-message,shape=main,pass=after-rewrite
- line=blank,shape=main,pass=after-rewrite
- line=malformed,shape=main,pass=after-rewrite

### key folder resolution

Test: `TestKeyDirMatrix`. Strategy: full factorial. Combinations run: 4 of 4 possible (4 after exclusions).

| Dimension | Levels |
|---|---|
| environment | unset, set |
| config | unset, set |

Combinations:

- environment=unset,config=unset
- environment=unset,config=set
- environment=set,config=unset
- environment=set,config=set

### key file integrity

Test: `TestKeyFileIntegrityMatrix`. Strategy: full factorial. Combinations run: 66 of 88 possible (66 after exclusions).

| Dimension | Levels |
|---|---|
| edit | unedited, unknown-field, version, id-not-hex, kdf, cipher, time-zero, time-huge, memory-tiny, memory-huge, threads-zero, threads-huge, salt-not-hex, salt-short, nonce-short, wrapped-not-hex, salt-altered, nonce-altered, wrapped-altered, wrapped-cut, cost-altered, id-altered |
| operation | read-id, unwrap |
| passphrase | right, wrong |

| Excluded | Combinations removed |
|---|---|
| reading the id takes no passphrase | 22 |

Combinations:

- edit=unedited,operation=read-id,passphrase=right
- edit=unedited,operation=unwrap,passphrase=right
- edit=unedited,operation=unwrap,passphrase=wrong
- edit=unknown-field,operation=read-id,passphrase=right
- edit=unknown-field,operation=unwrap,passphrase=right
- edit=unknown-field,operation=unwrap,passphrase=wrong
- edit=version,operation=read-id,passphrase=right
- edit=version,operation=unwrap,passphrase=right
- edit=version,operation=unwrap,passphrase=wrong
- edit=id-not-hex,operation=read-id,passphrase=right
- edit=id-not-hex,operation=unwrap,passphrase=right
- edit=id-not-hex,operation=unwrap,passphrase=wrong
- edit=kdf,operation=read-id,passphrase=right
- edit=kdf,operation=unwrap,passphrase=right
- edit=kdf,operation=unwrap,passphrase=wrong
- edit=cipher,operation=read-id,passphrase=right
- edit=cipher,operation=unwrap,passphrase=right
- edit=cipher,operation=unwrap,passphrase=wrong
- edit=time-zero,operation=read-id,passphrase=right
- edit=time-zero,operation=unwrap,passphrase=right
- edit=time-zero,operation=unwrap,passphrase=wrong
- edit=time-huge,operation=read-id,passphrase=right
- edit=time-huge,operation=unwrap,passphrase=right
- edit=time-huge,operation=unwrap,passphrase=wrong
- edit=memory-tiny,operation=read-id,passphrase=right
- edit=memory-tiny,operation=unwrap,passphrase=right
- edit=memory-tiny,operation=unwrap,passphrase=wrong
- edit=memory-huge,operation=read-id,passphrase=right
- edit=memory-huge,operation=unwrap,passphrase=right
- edit=memory-huge,operation=unwrap,passphrase=wrong
- edit=threads-zero,operation=read-id,passphrase=right
- edit=threads-zero,operation=unwrap,passphrase=right
- edit=threads-zero,operation=unwrap,passphrase=wrong
- edit=threads-huge,operation=read-id,passphrase=right
- edit=threads-huge,operation=unwrap,passphrase=right
- edit=threads-huge,operation=unwrap,passphrase=wrong
- edit=salt-not-hex,operation=read-id,passphrase=right
- edit=salt-not-hex,operation=unwrap,passphrase=right
- edit=salt-not-hex,operation=unwrap,passphrase=wrong
- edit=salt-short,operation=read-id,passphrase=right
- edit=salt-short,operation=unwrap,passphrase=right
- edit=salt-short,operation=unwrap,passphrase=wrong
- edit=nonce-short,operation=read-id,passphrase=right
- edit=nonce-short,operation=unwrap,passphrase=right
- edit=nonce-short,operation=unwrap,passphrase=wrong
- edit=wrapped-not-hex,operation=read-id,passphrase=right
- edit=wrapped-not-hex,operation=unwrap,passphrase=right
- edit=wrapped-not-hex,operation=unwrap,passphrase=wrong
- edit=salt-altered,operation=read-id,passphrase=right
- edit=salt-altered,operation=unwrap,passphrase=right
- edit=salt-altered,operation=unwrap,passphrase=wrong
- edit=nonce-altered,operation=read-id,passphrase=right
- edit=nonce-altered,operation=unwrap,passphrase=right
- edit=nonce-altered,operation=unwrap,passphrase=wrong
- edit=wrapped-altered,operation=read-id,passphrase=right
- edit=wrapped-altered,operation=unwrap,passphrase=right
- edit=wrapped-altered,operation=unwrap,passphrase=wrong
- edit=wrapped-cut,operation=read-id,passphrase=right
- edit=wrapped-cut,operation=unwrap,passphrase=right
- edit=wrapped-cut,operation=unwrap,passphrase=wrong
- edit=cost-altered,operation=read-id,passphrase=right
- edit=cost-altered,operation=unwrap,passphrase=right
- edit=cost-altered,operation=unwrap,passphrase=wrong
- edit=id-altered,operation=read-id,passphrase=right
- edit=id-altered,operation=unwrap,passphrase=right
- edit=id-altered,operation=unwrap,passphrase=wrong

### usage load filter

Test: `TestLoadFilterMatrix`. Strategy: full factorial. Combinations run: 18 of 20 possible (18 after exclusions).

| Dimension | Levels |
|---|---|
| filter | all, since, until, session, project, model, kind, profile, agent, agent-main |
| matches | some, none |

| Excluded | Combinations removed |
|---|---|
| an empty filter matches every row, so it cannot match none of a populated archive | 1 |
| the archive of this matrix always holds main-session requests, which agent "main" selects | 1 |

Combinations:

- filter=all,matches=some
- filter=since,matches=some
- filter=since,matches=none
- filter=until,matches=some
- filter=until,matches=none
- filter=session,matches=some
- filter=session,matches=none
- filter=project,matches=some
- filter=project,matches=none
- filter=model,matches=some
- filter=model,matches=none
- filter=kind,matches=some
- filter=kind,matches=none
- filter=profile,matches=some
- filter=profile,matches=none
- filter=agent,matches=some
- filter=agent,matches=none
- filter=agent-main,matches=some

### maintenance commands

Test: `TestMaintenanceCommandMatrix`. Strategy: full factorial. Combinations run: 72 of 72 possible (72 after exclusions).

| Dimension | Levels |
|---|---|
| command | sweep, ingest, backfill, repair, vacuum, rebuild-derived, rebuild-extras, doctor, doctor-full |
| archive | absent, empty, populated, encrypted-locked |
| flags | valid, unknown |

Combinations:

- command=sweep,archive=absent,flags=valid
- command=sweep,archive=absent,flags=unknown
- command=sweep,archive=empty,flags=valid
- command=sweep,archive=empty,flags=unknown
- command=sweep,archive=populated,flags=valid
- command=sweep,archive=populated,flags=unknown
- command=sweep,archive=encrypted-locked,flags=valid
- command=sweep,archive=encrypted-locked,flags=unknown
- command=ingest,archive=absent,flags=valid
- command=ingest,archive=absent,flags=unknown
- command=ingest,archive=empty,flags=valid
- command=ingest,archive=empty,flags=unknown
- command=ingest,archive=populated,flags=valid
- command=ingest,archive=populated,flags=unknown
- command=ingest,archive=encrypted-locked,flags=valid
- command=ingest,archive=encrypted-locked,flags=unknown
- command=backfill,archive=absent,flags=valid
- command=backfill,archive=absent,flags=unknown
- command=backfill,archive=empty,flags=valid
- command=backfill,archive=empty,flags=unknown
- command=backfill,archive=populated,flags=valid
- command=backfill,archive=populated,flags=unknown
- command=backfill,archive=encrypted-locked,flags=valid
- command=backfill,archive=encrypted-locked,flags=unknown
- command=repair,archive=absent,flags=valid
- command=repair,archive=absent,flags=unknown
- command=repair,archive=empty,flags=valid
- command=repair,archive=empty,flags=unknown
- command=repair,archive=populated,flags=valid
- command=repair,archive=populated,flags=unknown
- command=repair,archive=encrypted-locked,flags=valid
- command=repair,archive=encrypted-locked,flags=unknown
- command=vacuum,archive=absent,flags=valid
- command=vacuum,archive=absent,flags=unknown
- command=vacuum,archive=empty,flags=valid
- command=vacuum,archive=empty,flags=unknown
- command=vacuum,archive=populated,flags=valid
- command=vacuum,archive=populated,flags=unknown
- command=vacuum,archive=encrypted-locked,flags=valid
- command=vacuum,archive=encrypted-locked,flags=unknown
- command=rebuild-derived,archive=absent,flags=valid
- command=rebuild-derived,archive=absent,flags=unknown
- command=rebuild-derived,archive=empty,flags=valid
- command=rebuild-derived,archive=empty,flags=unknown
- command=rebuild-derived,archive=populated,flags=valid
- command=rebuild-derived,archive=populated,flags=unknown
- command=rebuild-derived,archive=encrypted-locked,flags=valid
- command=rebuild-derived,archive=encrypted-locked,flags=unknown
- command=rebuild-extras,archive=absent,flags=valid
- command=rebuild-extras,archive=absent,flags=unknown
- command=rebuild-extras,archive=empty,flags=valid
- command=rebuild-extras,archive=empty,flags=unknown
- command=rebuild-extras,archive=populated,flags=valid
- command=rebuild-extras,archive=populated,flags=unknown
- command=rebuild-extras,archive=encrypted-locked,flags=valid
- command=rebuild-extras,archive=encrypted-locked,flags=unknown
- command=doctor,archive=absent,flags=valid
- command=doctor,archive=absent,flags=unknown
- command=doctor,archive=empty,flags=valid
- command=doctor,archive=empty,flags=unknown
- command=doctor,archive=populated,flags=valid
- command=doctor,archive=populated,flags=unknown
- command=doctor,archive=encrypted-locked,flags=valid
- command=doctor,archive=encrypted-locked,flags=unknown
- command=doctor-full,archive=absent,flags=valid
- command=doctor-full,archive=absent,flags=unknown
- command=doctor-full,archive=empty,flags=valid
- command=doctor-full,archive=empty,flags=unknown
- command=doctor-full,archive=populated,flags=valid
- command=doctor-full,archive=populated,flags=unknown
- command=doctor-full,archive=encrypted-locked,flags=valid
- command=doctor-full,archive=encrypted-locked,flags=unknown

### maintenance-fault

Test: `TestMaintenanceFaultMatrix`. Strategy: full factorial. Combinations run: 120 of 120 possible (120 after exclusions).

| Dimension | Levels |
|---|---|
| pass | rederive, rebuild-extras, repair, enrich, backfill-extras |
| fault | none, cancelled, insert:messages, insert:chunks, insert:sessions, insert:file_changes, insert:tool_outputs, insert:meta, delete:chunks, delete:file_changes, delete:summaries, update:messages, update:summaries, update:tool_outputs, update:sessions, missing:messages, missing:chunks, missing:sessions, missing:file_changes, missing:tool_outputs, missing:summaries, missing:assets, missing:records, missing:files |

Combinations:

- pass=rederive,fault=none
- pass=rederive,fault=cancelled
- pass=rederive,fault=insert:messages
- pass=rederive,fault=insert:chunks
- pass=rederive,fault=insert:sessions
- pass=rederive,fault=insert:file_changes
- pass=rederive,fault=insert:tool_outputs
- pass=rederive,fault=insert:meta
- pass=rederive,fault=delete:chunks
- pass=rederive,fault=delete:file_changes
- pass=rederive,fault=delete:summaries
- pass=rederive,fault=update:messages
- pass=rederive,fault=update:summaries
- pass=rederive,fault=update:tool_outputs
- pass=rederive,fault=update:sessions
- pass=rederive,fault=missing:messages
- pass=rederive,fault=missing:chunks
- pass=rederive,fault=missing:sessions
- pass=rederive,fault=missing:file_changes
- pass=rederive,fault=missing:tool_outputs
- pass=rederive,fault=missing:summaries
- pass=rederive,fault=missing:assets
- pass=rederive,fault=missing:records
- pass=rederive,fault=missing:files
- pass=rebuild-extras,fault=none
- pass=rebuild-extras,fault=cancelled
- pass=rebuild-extras,fault=insert:messages
- pass=rebuild-extras,fault=insert:chunks
- pass=rebuild-extras,fault=insert:sessions
- pass=rebuild-extras,fault=insert:file_changes
- pass=rebuild-extras,fault=insert:tool_outputs
- pass=rebuild-extras,fault=insert:meta
- pass=rebuild-extras,fault=delete:chunks
- pass=rebuild-extras,fault=delete:file_changes
- pass=rebuild-extras,fault=delete:summaries
- pass=rebuild-extras,fault=update:messages
- pass=rebuild-extras,fault=update:summaries
- pass=rebuild-extras,fault=update:tool_outputs
- pass=rebuild-extras,fault=update:sessions
- pass=rebuild-extras,fault=missing:messages
- pass=rebuild-extras,fault=missing:chunks
- pass=rebuild-extras,fault=missing:sessions
- pass=rebuild-extras,fault=missing:file_changes
- pass=rebuild-extras,fault=missing:tool_outputs
- pass=rebuild-extras,fault=missing:summaries
- pass=rebuild-extras,fault=missing:assets
- pass=rebuild-extras,fault=missing:records
- pass=rebuild-extras,fault=missing:files
- pass=repair,fault=none
- pass=repair,fault=cancelled
- pass=repair,fault=insert:messages
- pass=repair,fault=insert:chunks
- pass=repair,fault=insert:sessions
- pass=repair,fault=insert:file_changes
- pass=repair,fault=insert:tool_outputs
- pass=repair,fault=insert:meta
- pass=repair,fault=delete:chunks
- pass=repair,fault=delete:file_changes
- pass=repair,fault=delete:summaries
- pass=repair,fault=update:messages
- pass=repair,fault=update:summaries
- pass=repair,fault=update:tool_outputs
- pass=repair,fault=update:sessions
- pass=repair,fault=missing:messages
- pass=repair,fault=missing:chunks
- pass=repair,fault=missing:sessions
- pass=repair,fault=missing:file_changes
- pass=repair,fault=missing:tool_outputs
- pass=repair,fault=missing:summaries
- pass=repair,fault=missing:assets
- pass=repair,fault=missing:records
- pass=repair,fault=missing:files
- pass=enrich,fault=none
- pass=enrich,fault=cancelled
- pass=enrich,fault=insert:messages
- pass=enrich,fault=insert:chunks
- pass=enrich,fault=insert:sessions
- pass=enrich,fault=insert:file_changes
- pass=enrich,fault=insert:tool_outputs
- pass=enrich,fault=insert:meta
- pass=enrich,fault=delete:chunks
- pass=enrich,fault=delete:file_changes
- pass=enrich,fault=delete:summaries
- pass=enrich,fault=update:messages
- pass=enrich,fault=update:summaries
- pass=enrich,fault=update:tool_outputs
- pass=enrich,fault=update:sessions
- pass=enrich,fault=missing:messages
- pass=enrich,fault=missing:chunks
- pass=enrich,fault=missing:sessions
- pass=enrich,fault=missing:file_changes
- pass=enrich,fault=missing:tool_outputs
- pass=enrich,fault=missing:summaries
- pass=enrich,fault=missing:assets
- pass=enrich,fault=missing:records
- pass=enrich,fault=missing:files
- pass=backfill-extras,fault=none
- pass=backfill-extras,fault=cancelled
- pass=backfill-extras,fault=insert:messages
- pass=backfill-extras,fault=insert:chunks
- pass=backfill-extras,fault=insert:sessions
- pass=backfill-extras,fault=insert:file_changes
- pass=backfill-extras,fault=insert:tool_outputs
- pass=backfill-extras,fault=insert:meta
- pass=backfill-extras,fault=delete:chunks
- pass=backfill-extras,fault=delete:file_changes
- pass=backfill-extras,fault=delete:summaries
- pass=backfill-extras,fault=update:messages
- pass=backfill-extras,fault=update:summaries
- pass=backfill-extras,fault=update:tool_outputs
- pass=backfill-extras,fault=update:sessions
- pass=backfill-extras,fault=missing:messages
- pass=backfill-extras,fault=missing:chunks
- pass=backfill-extras,fault=missing:sessions
- pass=backfill-extras,fault=missing:file_changes
- pass=backfill-extras,fault=missing:tool_outputs
- pass=backfill-extras,fault=missing:summaries
- pass=backfill-extras,fault=missing:assets
- pass=backfill-extras,fault=missing:records
- pass=backfill-extras,fault=missing:files

### open an archive

Test: `TestOpenMatrix`. Strategy: full factorial. Combinations run: 64 of 80 possible (64 after exclusions).

| Dimension | Levels |
|---|---|
| mode | read-write, read-only |
| file | absent, empty, plain, plain-earlier, encrypted |
| key | no-key-file, unlocked, wrong, locked |
| marker | none, present |

| Excluded | Combinations removed |
|---|---|
| a cached key can only be the wrong one for an archive that was encrypted with another; without an encrypted archive it is the unlocked case | 16 |

Combinations:

- mode=read-write,file=absent,key=no-key-file,marker=none
- mode=read-write,file=absent,key=no-key-file,marker=present
- mode=read-write,file=absent,key=unlocked,marker=none
- mode=read-write,file=absent,key=unlocked,marker=present
- mode=read-write,file=absent,key=locked,marker=none
- mode=read-write,file=absent,key=locked,marker=present
- mode=read-write,file=empty,key=no-key-file,marker=none
- mode=read-write,file=empty,key=no-key-file,marker=present
- mode=read-write,file=empty,key=unlocked,marker=none
- mode=read-write,file=empty,key=unlocked,marker=present
- mode=read-write,file=empty,key=locked,marker=none
- mode=read-write,file=empty,key=locked,marker=present
- mode=read-write,file=plain,key=no-key-file,marker=none
- mode=read-write,file=plain,key=no-key-file,marker=present
- mode=read-write,file=plain,key=unlocked,marker=none
- mode=read-write,file=plain,key=unlocked,marker=present
- mode=read-write,file=plain,key=locked,marker=none
- mode=read-write,file=plain,key=locked,marker=present
- mode=read-write,file=plain-earlier,key=no-key-file,marker=none
- mode=read-write,file=plain-earlier,key=no-key-file,marker=present
- mode=read-write,file=plain-earlier,key=unlocked,marker=none
- mode=read-write,file=plain-earlier,key=unlocked,marker=present
- mode=read-write,file=plain-earlier,key=locked,marker=none
- mode=read-write,file=plain-earlier,key=locked,marker=present
- mode=read-write,file=encrypted,key=no-key-file,marker=none
- mode=read-write,file=encrypted,key=no-key-file,marker=present
- mode=read-write,file=encrypted,key=unlocked,marker=none
- mode=read-write,file=encrypted,key=unlocked,marker=present
- mode=read-write,file=encrypted,key=wrong,marker=none
- mode=read-write,file=encrypted,key=wrong,marker=present
- mode=read-write,file=encrypted,key=locked,marker=none
- mode=read-write,file=encrypted,key=locked,marker=present
- mode=read-only,file=absent,key=no-key-file,marker=none
- mode=read-only,file=absent,key=no-key-file,marker=present
- mode=read-only,file=absent,key=unlocked,marker=none
- mode=read-only,file=absent,key=unlocked,marker=present
- mode=read-only,file=absent,key=locked,marker=none
- mode=read-only,file=absent,key=locked,marker=present
- mode=read-only,file=empty,key=no-key-file,marker=none
- mode=read-only,file=empty,key=no-key-file,marker=present
- mode=read-only,file=empty,key=unlocked,marker=none
- mode=read-only,file=empty,key=unlocked,marker=present
- mode=read-only,file=empty,key=locked,marker=none
- mode=read-only,file=empty,key=locked,marker=present
- mode=read-only,file=plain,key=no-key-file,marker=none
- mode=read-only,file=plain,key=no-key-file,marker=present
- mode=read-only,file=plain,key=unlocked,marker=none
- mode=read-only,file=plain,key=unlocked,marker=present
- mode=read-only,file=plain,key=locked,marker=none
- mode=read-only,file=plain,key=locked,marker=present
- mode=read-only,file=plain-earlier,key=no-key-file,marker=none
- mode=read-only,file=plain-earlier,key=no-key-file,marker=present
- mode=read-only,file=plain-earlier,key=unlocked,marker=none
- mode=read-only,file=plain-earlier,key=unlocked,marker=present
- mode=read-only,file=plain-earlier,key=locked,marker=none
- mode=read-only,file=plain-earlier,key=locked,marker=present
- mode=read-only,file=encrypted,key=no-key-file,marker=none
- mode=read-only,file=encrypted,key=no-key-file,marker=present
- mode=read-only,file=encrypted,key=unlocked,marker=none
- mode=read-only,file=encrypted,key=unlocked,marker=present
- mode=read-only,file=encrypted,key=wrong,marker=none
- mode=read-only,file=encrypted,key=wrong,marker=present
- mode=read-only,file=encrypted,key=locked,marker=none
- mode=read-only,file=encrypted,key=locked,marker=present

### provider replies

Test: `TestReplyMatrix`. Strategy: full factorial. Combinations run: 109 of 140 possible (109 after exclusions).

| Dimension | Levels |
|---|---|
| provider | ollama, openai, anthropic, bedrock |
| operation | embed documents, embed query, summarize, embedder health, summarizer health |
| reply | ok, unauthorized, throttled once, server error, server down, malformed, wrong dimensions |

| Excluded | Combinations removed |
|---|---|
| Anthropic has no embeddings endpoint, so there is no anthropic embedder (EmbedConfig.Validate refuses it) | 21 |
| a summarizer's answer holds no vectors, so it cannot have the wrong dimensions | 8 |
| the health check of the ollama and openai embedders reads the model list, which holds no vectors | 2 |

Combinations:

- provider=ollama,operation=embed documents,reply=ok
- provider=ollama,operation=embed documents,reply=unauthorized
- provider=ollama,operation=embed documents,reply=throttled once
- provider=ollama,operation=embed documents,reply=server error
- provider=ollama,operation=embed documents,reply=server down
- provider=ollama,operation=embed documents,reply=malformed
- provider=ollama,operation=embed documents,reply=wrong dimensions
- provider=ollama,operation=embed query,reply=ok
- provider=ollama,operation=embed query,reply=unauthorized
- provider=ollama,operation=embed query,reply=throttled once
- provider=ollama,operation=embed query,reply=server error
- provider=ollama,operation=embed query,reply=server down
- provider=ollama,operation=embed query,reply=malformed
- provider=ollama,operation=embed query,reply=wrong dimensions
- provider=ollama,operation=summarize,reply=ok
- provider=ollama,operation=summarize,reply=unauthorized
- provider=ollama,operation=summarize,reply=throttled once
- provider=ollama,operation=summarize,reply=server error
- provider=ollama,operation=summarize,reply=server down
- provider=ollama,operation=summarize,reply=malformed
- provider=ollama,operation=embedder health,reply=ok
- provider=ollama,operation=embedder health,reply=unauthorized
- provider=ollama,operation=embedder health,reply=throttled once
- provider=ollama,operation=embedder health,reply=server error
- provider=ollama,operation=embedder health,reply=server down
- provider=ollama,operation=embedder health,reply=malformed
- provider=ollama,operation=summarizer health,reply=ok
- provider=ollama,operation=summarizer health,reply=unauthorized
- provider=ollama,operation=summarizer health,reply=throttled once
- provider=ollama,operation=summarizer health,reply=server error
- provider=ollama,operation=summarizer health,reply=server down
- provider=ollama,operation=summarizer health,reply=malformed
- provider=openai,operation=embed documents,reply=ok
- provider=openai,operation=embed documents,reply=unauthorized
- provider=openai,operation=embed documents,reply=throttled once
- provider=openai,operation=embed documents,reply=server error
- provider=openai,operation=embed documents,reply=server down
- provider=openai,operation=embed documents,reply=malformed
- provider=openai,operation=embed documents,reply=wrong dimensions
- provider=openai,operation=embed query,reply=ok
- provider=openai,operation=embed query,reply=unauthorized
- provider=openai,operation=embed query,reply=throttled once
- provider=openai,operation=embed query,reply=server error
- provider=openai,operation=embed query,reply=server down
- provider=openai,operation=embed query,reply=malformed
- provider=openai,operation=embed query,reply=wrong dimensions
- provider=openai,operation=summarize,reply=ok
- provider=openai,operation=summarize,reply=unauthorized
- provider=openai,operation=summarize,reply=throttled once
- provider=openai,operation=summarize,reply=server error
- provider=openai,operation=summarize,reply=server down
- provider=openai,operation=summarize,reply=malformed
- provider=openai,operation=embedder health,reply=ok
- provider=openai,operation=embedder health,reply=unauthorized
- provider=openai,operation=embedder health,reply=throttled once
- provider=openai,operation=embedder health,reply=server error
- provider=openai,operation=embedder health,reply=server down
- provider=openai,operation=embedder health,reply=malformed
- provider=openai,operation=summarizer health,reply=ok
- provider=openai,operation=summarizer health,reply=unauthorized
- provider=openai,operation=summarizer health,reply=throttled once
- provider=openai,operation=summarizer health,reply=server error
- provider=openai,operation=summarizer health,reply=server down
- provider=openai,operation=summarizer health,reply=malformed
- provider=anthropic,operation=summarize,reply=ok
- provider=anthropic,operation=summarize,reply=unauthorized
- provider=anthropic,operation=summarize,reply=throttled once
- provider=anthropic,operation=summarize,reply=server error
- provider=anthropic,operation=summarize,reply=server down
- provider=anthropic,operation=summarize,reply=malformed
- provider=anthropic,operation=summarizer health,reply=ok
- provider=anthropic,operation=summarizer health,reply=unauthorized
- provider=anthropic,operation=summarizer health,reply=throttled once
- provider=anthropic,operation=summarizer health,reply=server error
- provider=anthropic,operation=summarizer health,reply=server down
- provider=anthropic,operation=summarizer health,reply=malformed
- provider=bedrock,operation=embed documents,reply=ok
- provider=bedrock,operation=embed documents,reply=unauthorized
- provider=bedrock,operation=embed documents,reply=throttled once
- provider=bedrock,operation=embed documents,reply=server error
- provider=bedrock,operation=embed documents,reply=server down
- provider=bedrock,operation=embed documents,reply=malformed
- provider=bedrock,operation=embed documents,reply=wrong dimensions
- provider=bedrock,operation=embed query,reply=ok
- provider=bedrock,operation=embed query,reply=unauthorized
- provider=bedrock,operation=embed query,reply=throttled once
- provider=bedrock,operation=embed query,reply=server error
- provider=bedrock,operation=embed query,reply=server down
- provider=bedrock,operation=embed query,reply=malformed
- provider=bedrock,operation=embed query,reply=wrong dimensions
- provider=bedrock,operation=summarize,reply=ok
- provider=bedrock,operation=summarize,reply=unauthorized
- provider=bedrock,operation=summarize,reply=throttled once
- provider=bedrock,operation=summarize,reply=server error
- provider=bedrock,operation=summarize,reply=server down
- provider=bedrock,operation=summarize,reply=malformed
- provider=bedrock,operation=embedder health,reply=ok
- provider=bedrock,operation=embedder health,reply=unauthorized
- provider=bedrock,operation=embedder health,reply=throttled once
- provider=bedrock,operation=embedder health,reply=server error
- provider=bedrock,operation=embedder health,reply=server down
- provider=bedrock,operation=embedder health,reply=malformed
- provider=bedrock,operation=embedder health,reply=wrong dimensions
- provider=bedrock,operation=summarizer health,reply=ok
- provider=bedrock,operation=summarizer health,reply=unauthorized
- provider=bedrock,operation=summarizer health,reply=throttled once
- provider=bedrock,operation=summarizer health,reply=server error
- provider=bedrock,operation=summarizer health,reply=server down
- provider=bedrock,operation=summarizer health,reply=malformed

### restore-selection

Test: `TestRestoreSelectionMatrix`. Strategy: pairwise. Combinations run: 24 of 96 possible (90 after exclusions).

| Dimension | Levels |
|---|---|
| id | session, memory, plans, one-plan, paste-cache, tasks, uploads, unknown |
| options | none, file-history, profile-dirs |
| destination | to-folder, in-place |
| target | free, taken |

| Excluded | Combinations removed |
|---|---|
| an id with no archived file has no target that could be taken | 6 |

Combinations:

- id=session,options=none,destination=to-folder,target=free
- id=session,options=file-history,destination=in-place,target=taken
- id=memory,options=profile-dirs,destination=to-folder,target=taken
- id=plans,options=profile-dirs,destination=in-place,target=free
- id=one-plan,options=none,destination=in-place,target=taken
- id=one-plan,options=file-history,destination=to-folder,target=free
- id=memory,options=none,destination=in-place,target=free
- id=plans,options=none,destination=to-folder,target=taken
- id=paste-cache,options=none,destination=to-folder,target=free
- id=paste-cache,options=file-history,destination=in-place,target=taken
- id=tasks,options=none,destination=to-folder,target=free
- id=tasks,options=file-history,destination=in-place,target=taken
- id=uploads,options=none,destination=to-folder,target=free
- id=uploads,options=file-history,destination=in-place,target=taken
- id=unknown,options=none,destination=to-folder,target=free
- id=unknown,options=file-history,destination=in-place,target=free
- id=session,options=profile-dirs,destination=to-folder,target=free
- id=memory,options=file-history,destination=to-folder,target=free
- id=plans,options=file-history,destination=to-folder,target=free
- id=one-plan,options=profile-dirs,destination=to-folder,target=free
- id=paste-cache,options=profile-dirs,destination=to-folder,target=free
- id=tasks,options=profile-dirs,destination=to-folder,target=free
- id=uploads,options=profile-dirs,destination=to-folder,target=free
- id=unknown,options=profile-dirs,destination=to-folder,target=free

### search filters

Test: `TestRunFilterMatrix`. Strategy: pairwise. Combinations run: 30 of 720 possible (720 after exclusions).

| Dimension | Levels |
|---|---|
| mode | auto, fts, vector, hybrid |
| index | text+vectors, text-only, empty |
| filter | since, project, role, kind, profile, none |
| query | words, quoted phrase, identifier, unknown identifier, punctuation |
| embedder | up, down |

Combinations:

- mode=auto,index=text+vectors,filter=since,query=words,embedder=up
- mode=auto,index=text-only,filter=project,query=quoted phrase,embedder=down
- mode=fts,index=text+vectors,filter=role,query=identifier,embedder=down
- mode=fts,index=text-only,filter=kind,query=unknown identifier,embedder=up
- mode=vector,index=empty,filter=since,query=unknown identifier,embedder=down
- mode=hybrid,index=empty,filter=project,query=identifier,embedder=up
- mode=vector,index=text+vectors,filter=profile,query=quoted phrase,embedder=up
- mode=hybrid,index=text+vectors,filter=kind,query=punctuation,embedder=down
- mode=auto,index=empty,filter=role,query=punctuation,embedder=up
- mode=fts,index=empty,filter=profile,query=words,embedder=down
- mode=vector,index=text-only,filter=none,query=words,embedder=up
- mode=auto,index=text+vectors,filter=none,query=unknown identifier,embedder=down
- mode=auto,index=text-only,filter=profile,query=identifier,embedder=up
- mode=fts,index=text-only,filter=since,query=punctuation,embedder=up
- mode=fts,index=empty,filter=none,query=quoted phrase,embedder=up
- mode=hybrid,index=text-only,filter=role,query=words,embedder=up
- mode=vector,index=text+vectors,filter=project,query=punctuation,embedder=up
- mode=vector,index=empty,filter=kind,query=identifier,embedder=up
- mode=hybrid,index=text+vectors,filter=since,query=quoted phrase,embedder=up
- mode=hybrid,index=text+vectors,filter=profile,query=unknown identifier,embedder=up
- mode=auto,index=text+vectors,filter=kind,query=words,embedder=up
- mode=fts,index=text+vectors,filter=project,query=words,embedder=up
- mode=vector,index=text+vectors,filter=role,query=quoted phrase,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=identifier,embedder=up
- mode=auto,index=text+vectors,filter=since,query=identifier,embedder=up
- mode=auto,index=text+vectors,filter=project,query=unknown identifier,embedder=up
- mode=auto,index=text+vectors,filter=role,query=unknown identifier,embedder=up
- mode=auto,index=text+vectors,filter=kind,query=quoted phrase,embedder=up
- mode=auto,index=text+vectors,filter=profile,query=punctuation,embedder=up
- mode=auto,index=text+vectors,filter=none,query=punctuation,embedder=up

### summarize run

Test: `TestRunMatrix`. Strategy: full factorial. Combinations run: 45 of 45 possible (45 after exclusions).

| Dimension | Levels |
|---|---|
| kind | tool, change, asset |
| reply | summary, empty, refused, down, timeout |
| earlier failure | none, parked, retried |

Combinations:

- kind=tool,reply=summary,earlier failure=none
- kind=tool,reply=summary,earlier failure=parked
- kind=tool,reply=summary,earlier failure=retried
- kind=tool,reply=empty,earlier failure=none
- kind=tool,reply=empty,earlier failure=parked
- kind=tool,reply=empty,earlier failure=retried
- kind=tool,reply=refused,earlier failure=none
- kind=tool,reply=refused,earlier failure=parked
- kind=tool,reply=refused,earlier failure=retried
- kind=tool,reply=down,earlier failure=none
- kind=tool,reply=down,earlier failure=parked
- kind=tool,reply=down,earlier failure=retried
- kind=tool,reply=timeout,earlier failure=none
- kind=tool,reply=timeout,earlier failure=parked
- kind=tool,reply=timeout,earlier failure=retried
- kind=change,reply=summary,earlier failure=none
- kind=change,reply=summary,earlier failure=parked
- kind=change,reply=summary,earlier failure=retried
- kind=change,reply=empty,earlier failure=none
- kind=change,reply=empty,earlier failure=parked
- kind=change,reply=empty,earlier failure=retried
- kind=change,reply=refused,earlier failure=none
- kind=change,reply=refused,earlier failure=parked
- kind=change,reply=refused,earlier failure=retried
- kind=change,reply=down,earlier failure=none
- kind=change,reply=down,earlier failure=parked
- kind=change,reply=down,earlier failure=retried
- kind=change,reply=timeout,earlier failure=none
- kind=change,reply=timeout,earlier failure=parked
- kind=change,reply=timeout,earlier failure=retried
- kind=asset,reply=summary,earlier failure=none
- kind=asset,reply=summary,earlier failure=parked
- kind=asset,reply=summary,earlier failure=retried
- kind=asset,reply=empty,earlier failure=none
- kind=asset,reply=empty,earlier failure=parked
- kind=asset,reply=empty,earlier failure=retried
- kind=asset,reply=refused,earlier failure=none
- kind=asset,reply=refused,earlier failure=parked
- kind=asset,reply=refused,earlier failure=retried
- kind=asset,reply=down,earlier failure=none
- kind=asset,reply=down,earlier failure=parked
- kind=asset,reply=down,earlier failure=retried
- kind=asset,reply=timeout,earlier failure=none
- kind=asset,reply=timeout,earlier failure=parked
- kind=asset,reply=timeout,earlier failure=retried

### search routing

Test: `TestRunRoutingMatrix`. Strategy: full factorial. Combinations run: 80 of 80 possible (80 after exclusions).

| Dimension | Levels |
|---|---|
| mode | auto, fts, vector, hybrid |
| index | text+vectors, text-only |
| filter | none |
| query | words, quoted phrase, identifier, unknown identifier, punctuation |
| embedder | up, down |

Combinations:

- mode=auto,index=text+vectors,filter=none,query=words,embedder=up
- mode=auto,index=text+vectors,filter=none,query=words,embedder=down
- mode=auto,index=text+vectors,filter=none,query=quoted phrase,embedder=up
- mode=auto,index=text+vectors,filter=none,query=quoted phrase,embedder=down
- mode=auto,index=text+vectors,filter=none,query=identifier,embedder=up
- mode=auto,index=text+vectors,filter=none,query=identifier,embedder=down
- mode=auto,index=text+vectors,filter=none,query=unknown identifier,embedder=up
- mode=auto,index=text+vectors,filter=none,query=unknown identifier,embedder=down
- mode=auto,index=text+vectors,filter=none,query=punctuation,embedder=up
- mode=auto,index=text+vectors,filter=none,query=punctuation,embedder=down
- mode=auto,index=text-only,filter=none,query=words,embedder=up
- mode=auto,index=text-only,filter=none,query=words,embedder=down
- mode=auto,index=text-only,filter=none,query=quoted phrase,embedder=up
- mode=auto,index=text-only,filter=none,query=quoted phrase,embedder=down
- mode=auto,index=text-only,filter=none,query=identifier,embedder=up
- mode=auto,index=text-only,filter=none,query=identifier,embedder=down
- mode=auto,index=text-only,filter=none,query=unknown identifier,embedder=up
- mode=auto,index=text-only,filter=none,query=unknown identifier,embedder=down
- mode=auto,index=text-only,filter=none,query=punctuation,embedder=up
- mode=auto,index=text-only,filter=none,query=punctuation,embedder=down
- mode=fts,index=text+vectors,filter=none,query=words,embedder=up
- mode=fts,index=text+vectors,filter=none,query=words,embedder=down
- mode=fts,index=text+vectors,filter=none,query=quoted phrase,embedder=up
- mode=fts,index=text+vectors,filter=none,query=quoted phrase,embedder=down
- mode=fts,index=text+vectors,filter=none,query=identifier,embedder=up
- mode=fts,index=text+vectors,filter=none,query=identifier,embedder=down
- mode=fts,index=text+vectors,filter=none,query=unknown identifier,embedder=up
- mode=fts,index=text+vectors,filter=none,query=unknown identifier,embedder=down
- mode=fts,index=text+vectors,filter=none,query=punctuation,embedder=up
- mode=fts,index=text+vectors,filter=none,query=punctuation,embedder=down
- mode=fts,index=text-only,filter=none,query=words,embedder=up
- mode=fts,index=text-only,filter=none,query=words,embedder=down
- mode=fts,index=text-only,filter=none,query=quoted phrase,embedder=up
- mode=fts,index=text-only,filter=none,query=quoted phrase,embedder=down
- mode=fts,index=text-only,filter=none,query=identifier,embedder=up
- mode=fts,index=text-only,filter=none,query=identifier,embedder=down
- mode=fts,index=text-only,filter=none,query=unknown identifier,embedder=up
- mode=fts,index=text-only,filter=none,query=unknown identifier,embedder=down
- mode=fts,index=text-only,filter=none,query=punctuation,embedder=up
- mode=fts,index=text-only,filter=none,query=punctuation,embedder=down
- mode=vector,index=text+vectors,filter=none,query=words,embedder=up
- mode=vector,index=text+vectors,filter=none,query=words,embedder=down
- mode=vector,index=text+vectors,filter=none,query=quoted phrase,embedder=up
- mode=vector,index=text+vectors,filter=none,query=quoted phrase,embedder=down
- mode=vector,index=text+vectors,filter=none,query=identifier,embedder=up
- mode=vector,index=text+vectors,filter=none,query=identifier,embedder=down
- mode=vector,index=text+vectors,filter=none,query=unknown identifier,embedder=up
- mode=vector,index=text+vectors,filter=none,query=unknown identifier,embedder=down
- mode=vector,index=text+vectors,filter=none,query=punctuation,embedder=up
- mode=vector,index=text+vectors,filter=none,query=punctuation,embedder=down
- mode=vector,index=text-only,filter=none,query=words,embedder=up
- mode=vector,index=text-only,filter=none,query=words,embedder=down
- mode=vector,index=text-only,filter=none,query=quoted phrase,embedder=up
- mode=vector,index=text-only,filter=none,query=quoted phrase,embedder=down
- mode=vector,index=text-only,filter=none,query=identifier,embedder=up
- mode=vector,index=text-only,filter=none,query=identifier,embedder=down
- mode=vector,index=text-only,filter=none,query=unknown identifier,embedder=up
- mode=vector,index=text-only,filter=none,query=unknown identifier,embedder=down
- mode=vector,index=text-only,filter=none,query=punctuation,embedder=up
- mode=vector,index=text-only,filter=none,query=punctuation,embedder=down
- mode=hybrid,index=text+vectors,filter=none,query=words,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=words,embedder=down
- mode=hybrid,index=text+vectors,filter=none,query=quoted phrase,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=quoted phrase,embedder=down
- mode=hybrid,index=text+vectors,filter=none,query=identifier,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=identifier,embedder=down
- mode=hybrid,index=text+vectors,filter=none,query=unknown identifier,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=unknown identifier,embedder=down
- mode=hybrid,index=text+vectors,filter=none,query=punctuation,embedder=up
- mode=hybrid,index=text+vectors,filter=none,query=punctuation,embedder=down
- mode=hybrid,index=text-only,filter=none,query=words,embedder=up
- mode=hybrid,index=text-only,filter=none,query=words,embedder=down
- mode=hybrid,index=text-only,filter=none,query=quoted phrase,embedder=up
- mode=hybrid,index=text-only,filter=none,query=quoted phrase,embedder=down
- mode=hybrid,index=text-only,filter=none,query=identifier,embedder=up
- mode=hybrid,index=text-only,filter=none,query=identifier,embedder=down
- mode=hybrid,index=text-only,filter=none,query=unknown identifier,embedder=up
- mode=hybrid,index=text-only,filter=none,query=unknown identifier,embedder=down
- mode=hybrid,index=text-only,filter=none,query=punctuation,embedder=up
- mode=hybrid,index=text-only,filter=none,query=punctuation,embedder=down

### snapshot an archive

Test: `TestSnapshotMatrix`. Strategy: full factorial. Combinations run: 48 of 48 possible (48 after exclusions).

| Dimension | Levels |
|---|---|
| source | plain, encrypted, absent, migrating |
| destination | absent, exists |
| replace | no, yes |
| copy-key | none, key, bad-length |

Combinations:

- source=plain,destination=absent,replace=no,copy-key=none
- source=plain,destination=absent,replace=no,copy-key=key
- source=plain,destination=absent,replace=no,copy-key=bad-length
- source=plain,destination=absent,replace=yes,copy-key=none
- source=plain,destination=absent,replace=yes,copy-key=key
- source=plain,destination=absent,replace=yes,copy-key=bad-length
- source=plain,destination=exists,replace=no,copy-key=none
- source=plain,destination=exists,replace=no,copy-key=key
- source=plain,destination=exists,replace=no,copy-key=bad-length
- source=plain,destination=exists,replace=yes,copy-key=none
- source=plain,destination=exists,replace=yes,copy-key=key
- source=plain,destination=exists,replace=yes,copy-key=bad-length
- source=encrypted,destination=absent,replace=no,copy-key=none
- source=encrypted,destination=absent,replace=no,copy-key=key
- source=encrypted,destination=absent,replace=no,copy-key=bad-length
- source=encrypted,destination=absent,replace=yes,copy-key=none
- source=encrypted,destination=absent,replace=yes,copy-key=key
- source=encrypted,destination=absent,replace=yes,copy-key=bad-length
- source=encrypted,destination=exists,replace=no,copy-key=none
- source=encrypted,destination=exists,replace=no,copy-key=key
- source=encrypted,destination=exists,replace=no,copy-key=bad-length
- source=encrypted,destination=exists,replace=yes,copy-key=none
- source=encrypted,destination=exists,replace=yes,copy-key=key
- source=encrypted,destination=exists,replace=yes,copy-key=bad-length
- source=absent,destination=absent,replace=no,copy-key=none
- source=absent,destination=absent,replace=no,copy-key=key
- source=absent,destination=absent,replace=no,copy-key=bad-length
- source=absent,destination=absent,replace=yes,copy-key=none
- source=absent,destination=absent,replace=yes,copy-key=key
- source=absent,destination=absent,replace=yes,copy-key=bad-length
- source=absent,destination=exists,replace=no,copy-key=none
- source=absent,destination=exists,replace=no,copy-key=key
- source=absent,destination=exists,replace=no,copy-key=bad-length
- source=absent,destination=exists,replace=yes,copy-key=none
- source=absent,destination=exists,replace=yes,copy-key=key
- source=absent,destination=exists,replace=yes,copy-key=bad-length
- source=migrating,destination=absent,replace=no,copy-key=none
- source=migrating,destination=absent,replace=no,copy-key=key
- source=migrating,destination=absent,replace=no,copy-key=bad-length
- source=migrating,destination=absent,replace=yes,copy-key=none
- source=migrating,destination=absent,replace=yes,copy-key=key
- source=migrating,destination=absent,replace=yes,copy-key=bad-length
- source=migrating,destination=exists,replace=no,copy-key=none
- source=migrating,destination=exists,replace=no,copy-key=key
- source=migrating,destination=exists,replace=no,copy-key=bad-length
- source=migrating,destination=exists,replace=yes,copy-key=none
- source=migrating,destination=exists,replace=yes,copy-key=key
- source=migrating,destination=exists,replace=yes,copy-key=bad-length

