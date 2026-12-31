Feature: Work on a locked archive waits for the key and is done after unlock
  Once the archive is encrypted, a machine whose key is locked cannot open it:
  each command says so and names `session-index unlock` (encryption.go), and
  changes nothing. After unlock the same command does its work. catch-up exits
  1 when the archive cannot be opened (reference "Catch-up when idle").

  @S-LCK-01
  Scenario Outline: <command> on a locked archive, then after unlock
    Given <setup>
    And the archive is encrypted and its key is locked
    And I note the bytes of the archive file
    When I run "<command>"
    Then the exit code is 1
    And standard error contains "session-index unlock"
    And the archive file is byte for byte as it was
    When I unlock the archive
    And I run "<command>"
    Then the exit code is 0
    And <done>

    Examples:
      | command          | setup                             | done                                |
      | embed            | the archive is swept              | every chunk has its vector          |
      | summarize        | the archive is swept and embedded | the summaries table holds 3 ok rows |
      | catch-up --force | the archive is swept              | catchup.last says the run "ran" with 3 summarized items |
