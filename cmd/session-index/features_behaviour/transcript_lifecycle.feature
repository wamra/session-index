Feature: A transcript that changes between two runs is archived as it is now
  The archive keeps every complete transcript line, losslessly, and `restore`
  rebuilds a session byte for byte (README). A line without its newline is not
  complete yet and waits for the next run (ingest.readLine). A transcript that
  became shorter or whose start changed is a rewrite: it is archived again
  from its first line and the earlier lines are superseded, never deleted, and
  no longer searched (ingest.supersede). The transcript files are not needed
  once archived: a session whose file is gone is still searched and restored.

  The session of these scenarios mentions the word "zebrafish" in its first two
  lines.

  @S-LIF-01
  Scenario Outline: A transcript that <change> is archived again as it is now
    Given the archive is swept
    And the transcript <change>
    When I sweep the archive again
    Then the exit code is 0
    And the session restores byte for byte as the complete lines of its transcript
    And a full-text search for "zebrafish" finds <old> sessions
    And a full-text search for "<word>" finds <new> sessions

    Examples:
      | change                                              | word      | old | new |
      | gets a new line about "pelican"                     | pelican   | 1   | 1   |
      | gets a half-written line about "pelican"            | pelican   | 1   | 0   |

  @S-LIF-10
  @gap
  Scenario Outline: A transcript that <change> is restored as it is now
    Given the archive is swept
    And the transcript <change>
    When I sweep the archive again
    Then the session restores byte for byte as the complete lines of its transcript
    And a full-text search for "zebrafish" finds 0 sessions
    And a full-text search for "<word>" finds 1 session

    Examples:
      | change                                           | word      |
      | is rewritten with one line about "pelican"       | pelican   |
      | has the word "zebrafish" replaced by "pelicanes" | pelicanes |

  @S-LIF-02
  Scenario: A half-written line is archived once it is finished
    Given the transcript gets a half-written line about "pelican"
    And the archive is swept
    And the half-written line is finished
    When I sweep the archive again
    Then the session restores byte for byte as the complete lines of its transcript
    And a full-text search for "pelican" finds 1 session
    And the archive holds 5 live lines of the transcript

  @S-LIF-03
  Scenario: A rewrite keeps the earlier lines, superseded, and counts only the live ones
    Given the archive is swept
    And the transcript is rewritten with one line about "pelican"
    When I sweep the archive again
    Then the archive holds 1 live line of the transcript
    And the archive holds 4 superseded lines of the transcript
    And a full-text search for "zebrafish" finds 0 sessions
    And a full-text search for "pelican" finds 1 session

  @S-LIF-04
  Scenario: A session whose transcript was deleted is still searched and is put back in place
    Given the archive is swept
    And I keep a copy of the transcript
    And the transcript and the session folder are deleted
    When I sweep the archive again
    Then a full-text search for "zebrafish" finds 1 session
    When I restore the session in place
    Then the exit code is 0
    And the transcript is byte for byte the copy I kept
    And the transcript has the mode and the modification time it had
    And the session folder holds its tool-result file again

  @S-LIF-05
  Scenario: An in-place restore over a transcript that is still there is refused and changes nothing
    Given the archive is swept
    And I keep a copy of the transcript
    When I restore the session in place
    Then the exit code is 1
    And standard error contains "already exists"
    And the transcript is byte for byte the copy I kept

  @S-LIF-06
  Scenario: A transcript that was emptied leaves nothing to search and nothing to restore
    Given the archive is swept
    And the transcript is emptied
    When I sweep the archive again
    Then the exit code is 0
    And a full-text search for "zebrafish" finds 0 sessions
    And the session cannot be restored
    And the archive holds 0 live lines of the transcript
    And the archive holds 4 superseded lines of the transcript

  @S-LIF-07
  Scenario: Lines the hook archived are searched at once, without a sweep
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    And a transcript to ingest
    When the hook ingests it without asking for an embed
    Then a full-text search for "pelican" finds 1 session
    And the session restores byte for byte as the complete lines of its transcript

  @S-LIF-08
  Scenario: Sweeping an unchanged archive again adds and changes nothing
    Given the archive is swept
    And I note the archive's counts
    When I sweep the archive again
    And I sweep the archive again
    Then the archive's counts are the ones I noted

  @S-LIF-09
  @gap
  Scenario: A line changed past the first 4 KiB, in a transcript that also grew, is archived as it is now
    Given the archive is swept
    And the transcript has its last line changed and gets a new line about "pelican"
    When I sweep the archive again
    Then the session restores byte for byte as the complete lines of its transcript

  @S-LIF-11
  Scenario Outline: The changed files of a transcript that <change> are listed as it is now
    Given the archive is swept
    And the transcript <change>
    When I sweep the archive again
    And I run "files .go --json"
    Then the exit code is 0
    And the files listed are "<files>"

    Examples:
      | change                                     | files                    |
      | is left as it is                           | /src/main.go             |
      | gets an edit of "/src/other.go"            | /src/main.go,/src/other.go |
      | is rewritten with one line about "pelican" |                          |

  @S-LIF-12
  Scenario: The summaries of lines a rewrite replaced are no longer searched; the summary of the session's tool-result file stays
    Given the archive is summarized and embedded again
    And a full-text search for "quasarflux" finds 1 session
    And the transcript is rewritten with one line about "pelican"
    When I sweep the archive again
    Then no chunk of a superseded line is left
    And a full-text search for "quasarflux" finds 0 sessions
    And a full-text search for "zorblax" finds 1 session

  @S-LIF-13
  Scenario: A restore into a folder that already holds the transcript writes nothing
    Given the archive is swept
    And a restore folder that already holds the session's transcript
    When I restore the session into that folder
    Then the exit code is 1
    And the restore folder holds only that transcript

  @S-LIF-14
  Scenario: A session with a subagent restores both transcripts byte for byte
    Given the session has a subagent transcript
    And the archive is swept
    When I restore the session into a new folder
    Then the exit code is 0
    And the main and the subagent transcript are restored byte for byte

  @S-LIF-15
  Scenario: A rewrite of the same size is archived again, and only the new text is searched
    Given the archive is swept
    And the transcript has the word "zebrafish" replaced by "pelicanes"
    When I sweep the archive again
    Then the archive holds 4 live lines of the transcript
    And the archive holds 4 superseded lines of the transcript
    And a full-text search for "zebrafish" finds 0 sessions
    And a full-text search for "pelicanes" finds 1 session

  @S-LIF-16
  Scenario Outline: After a rewrite a <mode> search for "<query>" no longer finds the replaced lines
    Given the archive is swept and embedded
    And a <mode> search for "<query>" finds the session
    And the transcript is rewritten with one line about "pelican"
    When I sweep the archive again
    Then a <mode> search for "<query>" finds nothing
    And no vector is left without its chunk

    Examples:
      | mode   | query     |
      | vector | zebrafish |
      | hybrid | zebrafish |
      | fts    | foo()     |
