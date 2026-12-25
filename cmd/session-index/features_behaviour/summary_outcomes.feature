Feature: What happens to an item that is summarized, skipped or fails
  A summary row has a status. "ok" holds the summary text. "skipped" is an item
  that is never sent to a model on purpose, such as a binary tool-result file;
  its fail_reason says why. "failed" is an item the model refused or answered
  with nothing; it is parked until `summarize --retry-failed` removes the row.
  An item that timed out or was cut off has no row: it stays pending.

  The archive of these scenarios is one session with a changed file, a long
  tool output and a text tool-result file: three items to summarize. Scenarios
  that mention a binary file add one more file to the session before the first
  sweep.

  @S-OUT-01
  Scenario Outline: A binary tool-result file is recorded as skipped, never as failed
    Given a binary tool-result file "<file>" in the session
    And the archive is swept
    Then the summaries table holds 1 skipped row with reason "binary"
    And the summaries table holds 0 failed rows

    Examples:
      | file      |
      | shot.png  |
      | report.pdf |
      | photo.jpg |

  @S-OUT-02
  Scenario: status --json reports skipped apart from failed
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept
    When I run "status --json"
    Then the exit code is 0
    And the status count "summaries_skipped" is 1
    And the status count "summaries_failed" is 0
    And the "summarized" stage has 1 skipped and 0 failed
    And the status has an "info" check "summaries skipped" that says "1 binary tool-result files"

  @S-OUT-03
  Scenario: The status text names the skipped items and no failure
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept
    When I run "status"
    Then the exit code is 0
    And the "Summarized" line of the status says "1 skipped" and does not say "failed"

  @S-OUT-04
  Scenario: stats counts skipped items on their own
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept
    When I run "stats"
    Then standard output contains "summaries: 0 done, 0 failed, 1 skipped"

  @S-OUT-05
  Scenario: A skipped item raises no "summaries failed" warning
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept
    When I run "status --json"
    Then no attention item mentions "summaries failed"

  @S-OUT-06
  Scenario: A summarize run never sends a skipped item to the model
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept and embedded
    When I run "summarize"
    Then the exit code is 0
    And standard output contains "summarized 3 items (0 failed)"
    And the model server was sent 3 summarize requests
    And the summaries table holds 1 skipped row with reason "binary"

  @S-OUT-07
  Scenario: An item the model refuses is parked as failed with its reason and the model that failed it
    Given the archive is swept and embedded
    And the model refuses every summarize request with HTTP 400
    When I run "summarize"
    Then the exit code is 0
    And standard output contains "summarized 0 items (3 failed)"
    And the summaries table holds 3 failed rows with reason "http 400"
    And every failed row names the model "ollama:gemma4:e4b"
    And no failed row has summary text

  @S-OUT-08
  Scenario: A failed item is reported as a failure with the command that retries it
    Given the archive is swept and embedded
    And the model refuses every summarize request with HTTP 400
    And I run "summarize"
    When I run "status --json"
    Then the "summarized" stage has 0 skipped and 3 failed
    And an attention item says "3 summaries failed" and suggests "session-index summarize --retry-failed"

  @S-OUT-09
  Scenario: summarize --retry-failed removes the failed rows and leaves the skipped one
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept and embedded
    And the model refuses every summarize request with HTTP 400
    And I run "summarize"
    And the model answers every summarize request again
    When I run "summarize --retry-failed"
    Then the exit code is 0
    And standard output contains "retry-failed: removed 3 parked failures"
    And standard output contains "summarized 3 items (0 failed)"
    And the summaries table holds 1 skipped row with reason "binary"
    And the summaries table holds 0 failed rows

  @S-OUT-10
  Scenario: Retrying and sweeping again leaves the skipped row exactly as it was
    Given a binary tool-result file "shot.png" in the session
    And the archive is swept and embedded
    And I note the id of the skipped summary row
    When I run "summarize --retry-failed"
    And I sweep the archive again
    Then the skipped summary row has the id I noted
    And the summaries table holds 1 skipped row with reason "binary"
    And the summaries table holds 3 ok rows

  @S-OUT-11
  Scenario: --retry-failed with a reason removes only the failures with that reason
    Given the archive is swept and embedded
    And a failed summary with reason "http 400" for the changed file
    And a failed summary with reason "empty" for the text tool-result file
    When I run "summarize --retry-failed empty --max 0 --ignore-backlog"
    Then standard output contains "retry-failed: removed 1 parked failures"
    And the summaries table holds 1 failed row with reason "http 400"

  @S-OUT-12
  Scenario: Migration 4 converts the old failed markers once
    Given an archive written before the summary state existed, holding a finished summary, a parked failure "http 400" and a binary marker
    When I run "sweep"
    Then the summary rows read "ok||ollama:m|a summary", "failed|http 400||" and "skipped|binary||"
    When I run "sweep"
    Then the summary rows read "ok||ollama:m|a summary", "failed|http 400||" and "skipped|binary||"

  @S-OUT-13
  Scenario: Migration 4 is breaking, so a binary that does not know it must not write
    Given an archive written before the summary state existed, holding a finished summary, a parked failure "http 400" and a binary marker
    When I run "sweep"
    Then migration 4 is recorded as breaking
    Given the archive records a breaking migration from a newer version
    When I run "sweep"
    Then the exit code is 1
    And standard error contains "newer session-index"
    When I run "stats"
    Then the exit code is 0

  @S-OUT-14
  Scenario Outline: A command that only reads reports correctly on an archive that was not migrated yet
    Given an archive written before the summary state existed, holding a finished summary, a parked failure "http 400" and a binary marker
    When I run "<command>"
    Then the exit code is 0
    And standard output contains "<expected>"
    And the archive still has no summary state columns

    Examples:
      | command       | expected                                       |
      | stats         | summaries: 1 done, 1 failed, 1 skipped         |
      | status --json | "summaries_skipped": 1                         |
