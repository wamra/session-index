Feature: A run that is stopped, limited or overlaps another loses nothing
  `embed`, `summarize`, `sweep` and `backfill` stop on SIGINT or SIGTERM: work
  not yet written stays pending, their locks are released and they exit with
  code 130 (README "Safe to leave on"); the scenarios here stop `summarize` and
  `embed`, each a process of its own. A run limited by --max or by its time
  limit leaves the rest for the next run, which does it once. Read commands
  work while another connection holds the write lock (README "Reads are
  read-only"). Writers that start while the write lock is held wait for it, and
  once it is let go each line is archived once. catch-up takes the same embed
  and summarize locks as the other commands, so it never runs beside them
  (reference "Catch-up when idle").

  @S-INT-01
  Scenario Outline: <command> stopped by <signal> while the model is answering
    Given <setup>
    And the model server takes 30 seconds for every request
    When "<command>" runs as its own process and gets <signal> once the model server has its first request
    Then that process exits with code 130
    And <pending>
    When the model server answers at once again
    And I run "<command>"
    Then the exit code is 0
    And <done>

    Examples:
      | command   | signal  | setup                             | pending                                        | done                                   |
      | summarize | SIGINT  | the archive is swept and embedded | 3 items are still waiting for a summary        | the summaries table holds 3 ok rows    |
      | embed     | SIGTERM | the archive is swept              | every chunk is still waiting for its vector    | every chunk has its vector             |

  @S-INT-02
  Scenario: A summarize run limited by --max leaves the rest, and the next run does each item once
    Given the archive is swept and embedded
    When I run "summarize --max 1"
    Then the exit code is 0
    And the summaries table holds 1 ok row
    And 2 items are still waiting for a summary
    When I run "summarize"
    Then the summaries table holds 3 ok rows
    And the model server was sent 3 summarize requests

  @S-INT-03
  Scenario: A summarize run stopped at its time limit is finished by the next run
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    And I run "summarize --budget 1s"
    And standard output contains "stopped at the budget of 1s"
    And the summaries table holds 0 ok rows
    And the model server answers at once again
    When I run "summarize"
    Then the exit code is 0
    And the summaries table holds 3 ok rows
    And the summaries table holds 0 failed rows

  @S-INT-04
  @gap
  Scenario: An embed run limited by --max leaves the rest for the next run
    Given the archive is swept
    When I run "embed --max 1 --batch 1"
    Then the exit code is 0
    And 1 chunk has its vector
    When I run "embed"
    Then every chunk has its vector

  @S-INT-05
  Scenario Outline: <command> answers while another connection holds the archive's write lock
    Given the archive is swept and embedded
    And another connection holds the archive's write lock
    When I run "<command>"
    Then the exit code is 0
    And standard output contains "<expected>"

    Examples:
      | command                      | expected                    |
      | search zebrafish --mode fts  | zebrafish                   |
      | show 22222222                | [user]                      |
      | stats                        | records                     |
      | status --json                | "indexes"                   |
      | files main.go                | /src/main.go                |
      | usage --by day --own         | 2026-                       |

  @S-INT-06
  Scenario: Two sweeps that waited for the same write lock, each its own process, archive each line once
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    When two sweeps start while another connection holds the archive's write lock, and it is let go once both wait
    Then both exit with code 0
    And the archive holds 5 live lines of the transcript
    And the archive holds 0 superseded lines of the transcript

  @S-INT-07
  Scenario: The hook and a sweep that waited for the same write lock, each its own process, archive each line once
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    And a transcript to ingest
    When the hook and a sweep start while another connection holds the archive's write lock, and it is let go once both wait
    Then both exit with code 0
    And the archive holds 5 live lines of the transcript
    And the archive holds 0 superseded lines of the transcript

  @S-INT-08
  Scenario: catch-up while another embed run holds the embed lock embeds nothing beside it
    Given the archive is swept
    And another embed run holds the embed lock
    When I run "catch-up --force"
    Then the exit code is 0
    And the model server was sent 0 embed requests
    And every chunk is still waiting for its vector

  @S-INT-09
  Scenario: catch-up while another summarize run holds the summarize lock embeds but does not summarize
    Given the archive is swept
    And another summarize run holds the summarize lock
    When I run "catch-up --force"
    Then the exit code is 0
    And every chunk has its vector
    And the model server was sent 0 summarize requests
    And 3 items are still waiting for a summary

  @S-INT-10
  Scenario: A sweep and an embed that waited for the same write lock, each its own process, both finish and archive each line once
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    When a sweep and an embed start while another connection holds the archive's write lock, and it is let go once both wait
    Then both exit with code 0
    And the archive holds 5 live lines of the transcript
    And the archive holds 0 superseded lines of the transcript
