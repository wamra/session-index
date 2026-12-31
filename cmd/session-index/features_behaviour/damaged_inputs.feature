Feature: Damaged or missing inputs never cost what was already archived
  Every physical transcript line is stored as it is, whatever it holds, and a
  session restores byte for byte (README "Lossless"). A line that is not a
  record the archive understands is kept but has nothing to search; the lines
  around it are archived as usual. Hooks never fail a session (README "Safe to
  leave on"): whatever the hook is given, it exits 0. An archive file that
  cannot be opened is refused and left exactly as it was.

  @S-DMG-01
  Scenario Outline: A transcript with <bad> between two good lines
    Given a second session whose middle line is <bad> about "heron"
    When I sweep the archive
    Then the exit code is 0
    And a full-text search for "kestrel" finds 1 session
    And a full-text search for "heron" finds <found> sessions
    And the second session restores byte for byte
    And the archive holds 3 live lines of the second session

    Examples:
      | bad                                    | found |
      | text that is not JSON                  | 0     |
      | a JSON array                           | 0     |
      | a record of a type nobody knows        | 0     |
      | a user line with invalid UTF-8 bytes   | 1     |
      | a user line with a NUL character       | 1     |
      | a user line ending in a carriage return | 1    |

  @S-DMG-02
  Scenario Outline: The hook is given <input> and still exits 0
    Given the archive is swept
    And I note the archive's counts
    When the hook is given <input>
    Then the exit code is 0
    And standard output is empty
    And the archive's lines are the ones I noted
    And standard error <says>

    Examples:
      | input                                   | says                                                   |
      | a JSON object without a transcript path | contains "missing transcript_path"                     |
      | a transcript path that is a folder      | contains "is not a recognised transcript path"         |
      | a transcript path of an empty file      | is empty                                               |
      | a JSON array instead of an object       | contains "cannot unmarshal array"                      |

  @S-DMG-03
  Scenario Outline: An archive file that holds <damage> is refused and left as it was
    Given the archive file holds <damage>
    When I run "sweep"
    Then the exit code is 1
    And standard error contains "<says>"
    And the archive file is byte for byte as it was
    When I run "stats"
    Then the exit code is 1
    And the archive file is byte for byte as it was

    Examples:
      | damage                           | says                                     |
      | 8 KiB of random bytes            | is not a plaintext SQLite database       |
      | a SQLite header and nothing else | file is not a database                   |

  @S-DMG-04
  Scenario: An archive file of zero bytes is taken as a new archive
    Given the archive file holds nothing
    When I run "sweep"
    Then the exit code is 0
    And a full-text search for "zebrafish" finds 1 session

  @S-DMG-05
  Scenario: An archive cut to half its size fails the check of doctor
    Given the archive is swept
    And the archive file is cut to half its size
    When I run "doctor"
    Then the exit code is 1
    And standard error contains "database disk image is malformed"

  @S-DMG-06
  Scenario: A transcript that cannot be read does not stop the others from being archived
    Given a second session whose middle line is text that is not JSON about "heron"
    And the transcript of the session cannot be read
    When I run "sweep"
    Then a full-text search for "kestrel" finds 1 session
    And a full-text search for "zebrafish" finds 0 sessions
    And the transcript of the session is waiting to be tried again

  @S-DMG-07
  Scenario: A transcript that can be read again is archived once its wait is over
    Given the transcript of the session cannot be read
    And I run "sweep"
    And the transcript of the session can be read again
    And its wait to be tried again is over
    When I run "sweep"
    Then the exit code is 0
    And a full-text search for "zebrafish" finds 1 session
    And the transcript of the session is not waiting to be tried again

  @S-DMG-10
  Scenario: A transcript inside its wait to be tried again is left alone, even once it can be read
    Given the transcript of the session cannot be read
    And I run "sweep"
    And the transcript of the session can be read again
    When I run "sweep"
    Then a full-text search for "zebrafish" finds 0 sessions
    And the transcript of the session is waiting to be tried again

  @S-DMG-08
  @gap
  Scenario Outline: A read command works on an archive in a folder that cannot be written: <command>
    Given the archive is swept
    And the archive's folder cannot be written
    When I run "<command>"
    Then the exit code is 0
    And standard output contains "<expected>"

    Examples:
      | command                          | expected   |
      | search zebrafish --mode fts      | zebrafish  |
      | stats                            | records    |
      | status --json                    | "indexes"  |

  @S-DMG-09
  Scenario: A writer in a folder that cannot be written fails and the next run catches up
    Given the archive is swept
    And the transcript gets a new line about "pelican"
    And the archive's folder cannot be written
    When I run "sweep"
    Then the exit code is 1
    When the archive's folder can be written again
    Then a full-text search for "pelican" finds 0 sessions
    When I run "sweep"
    Then the exit code is 0
    And a full-text search for "pelican" finds 1 session
