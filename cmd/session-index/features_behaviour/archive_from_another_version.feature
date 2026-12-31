Feature: An archive that another version changed
  An archive records each one-time upgrade it has had (README "Upgrading to
  2.2"): an archive several releases behind gets the missing ones and keeps its
  rows; a release without one runs nothing. A breaking upgrade from a newer
  version stops this binary from writing; it still reads, and a hook never
  fails the session (README "Safe to leave on"). An upgrade from a newer
  version that is not breaking stops nothing.

  @S-UPG-01
  Scenario Outline: On an archive a newer version changed in a breaking way, <command> <outcome>
    Given <setup>
    And the transcript gets a new line about "pelican"
    And the archive records a breaking migration from a newer version
    When I run "<command>"
    Then the exit code is <code>
    And <effect>

    Examples:
      | command                     | outcome              | setup                             | code | effect                                           |
      | sweep                       | refuses to archive   | the archive is swept              | 1    | a full-text search for "pelican" finds 0 sessions |
      | embed                       | refuses to embed     | the archive is swept              | 1    | every chunk is still waiting for its vector      |
      | summarize                   | refuses to summarize | the archive is swept and embedded | 1    | the summaries table holds 0 ok rows              |
      | rebuild-derived             | refuses to rebuild   | the archive is swept and embedded | 1    | every chunk has its vector                       |
      | search zebrafish --mode fts | still reads          | the archive is swept              | 0    | standard output contains "zebrafish"             |
      | status --json               | still reads          | the archive is swept              | 0    | standard output contains "indexes"               |

  @S-UPG-02
  Scenario: The hook on an archive a newer version changed in a breaking way exits 0 and archives nothing
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    And the archive records a breaking migration from a newer version
    And a transcript to ingest
    When the hook ingests it without asking for an embed
    Then standard error contains "newer session-index"
    And a full-text search for "pelican" finds 0 sessions

  @S-UPG-03
  Scenario: An upgrade from a newer version that is not breaking stops nothing
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    And the archive records a migration from a newer version that is not breaking
    When I run "sweep"
    Then the exit code is 0
    And a full-text search for "pelican" finds 1 session

  @S-UPG-04
  Scenario: An archive whose record lost every upgrade but the first gets each recorded once, keeps its rows, and the next sweep records none again
    Given the archive is swept and embedded
    And I note the archive's counts
    And the archive has forgotten every upgrade but the first
    When I run "sweep"
    Then the exit code is 0
    And every upgrade is recorded once
    And the archive's counts are the ones I noted
    And a full-text search for "zebrafish" finds 1 session
    And I note when each upgrade was recorded
    When I run "sweep"
    Then every upgrade is recorded once
    And no upgrade was recorded again

  @S-UPG-05
  Scenario: The hook beside an interrupted encrypt run exits 0 and archives nothing
    Given the archive is swept and an encrypt run was interrupted
    And the transcript gets a new line about "pelican"
    And a transcript to ingest
    When the hook ingests it without asking for an embed
    Then standard error contains "encrypt --recover"
    When the mark of the interrupted encrypt run is removed
    Then the archive holds 4 live lines of the transcript
