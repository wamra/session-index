Feature: What a run leaves behind
  A background run has nobody watching it. What it complained about, how it
  went and what it did must be findable afterwards: embed.last (the last
  complaint, with the time), embed.log (what the detached run printed),
  metrics.jsonl (model calls) and, for catch-up, catchup.last and catchup.log.

  @S-REC-01
  Scenario: An embed run that complains leaves one line with the time in embed.last
    Given the archive is swept
    And the embedding model is not installed
    When I run "embed"
    Then embed.last holds a UTC timestamp and the words "is not installed at"
    And embed.last is one line

  @S-REC-02
  Scenario: A run that has nothing to complain about removes embed.last
    Given the archive is swept
    And the embedding model is not installed
    And I run "embed"
    And the embedding model is installed again
    When I run "embed"
    Then the exit code is 0
    And there is no embed.last

  @S-REC-03
  Scenario: status names the last complaint while chunks wait
    Given the archive is swept
    And the embedding model is not installed
    And I run "embed"
    When I run "status --json"
    Then an attention item says "The last embed run (" and "said: embed: model embeddinggemma is not installed"

  @S-REC-04
  Scenario: Model calls are counted in the metrics log
    Given the archive is swept and embedded
    When I run "summarize"
    Then the metrics log counts 3 summarize items and 0 failed summarize calls
    And the metrics log counts at least 1 embed call

  @S-REC-05
  Scenario: What the detached embed prints is appended to embed.log
    Given a transcript to ingest
    And the detached program prints "hello from the run"
    When the hook ingests it and starts the real embed run
    Then embed.log contains "hello from the run"

  @S-REC-06
  Scenario: A catch-up run leaves its outcome with the counts
    Given the archive is swept and embedded
    When I run "catch-up --force"
    Then the exit code is 0
    And catchup.last says the run "ran" with 3 summarized items
    And catchup.log has a line for the run

  @S-REC-07
  @gap
  Scenario: Every line a run writes to embed.log carries a UTC timestamp
    Given the archive is swept
    When I run "embed"
    Then every line of standard output starts with a UTC timestamp

  @S-REC-08
  @gap
  Scenario: The line written when the archive is locked carries a UTC timestamp
    Given the archive is swept
    And another process holds the archive's write lock
    When I run "embed"
    Then every line of standard error starts with a UTC timestamp

  @S-REC-09
  @gap
  Scenario: A summarize run leaves a record of its start, end, counts and why it stopped
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    When I run "summarize --budget 1s"
    Then the run history has an entry for "summarize" with a start, an end, 0 summarized items and the stop reason "budget"

  @S-REC-10
  @gap
  Scenario: A hook-started embed run leaves a record of its start, end and counts
    Given the archive is swept and embedded
    When I run "embed --summarize-budget 30s"
    Then the run history has an entry for "embed" with a start, an end, 3 summarized items and the stop reason "done"

  @S-REC-11
  @gap
  Scenario: The marker of a transcript that no longer exists is cleaned up
    Given the archive is swept
    And the transcript of the session is deleted
    When I sweep the archive again
    Then the archive no longer lists the transcript as a live file
