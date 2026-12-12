Feature: A wrong key never costs an encrypted archive its acknowledged data
  Opening an encrypted archive with the wrong key must fail with a wrong-key
  error and leave every file next to the archive exactly as it was, including a
  -wal that a killed writer left behind. Each scenario owns its archive, so the
  scenarios run in parallel.

  Scenario Outline: <opens> opens with the wrong key, <how>, archive <state>
    Given an encrypted archive holding <batches> acknowledged batches <state>
    And the key cached on this machine is wrong
    When <opens> opens are attempted <how>, read-write and read-only
    Then every open fails with a wrong-key error
    And the archive folder is byte for byte unchanged
    When the right key is cached again
    Then the archive opens and holds all <batches> acknowledged batches

    Examples: one after another (the last connection closes each time)
      | batches | state                            | opens | how                |
      | 25      | and a clean shutdown             | 1     | one after another  |
      | 25      | left in a WAL by a killed writer | 1     | one after another  |
      | 25      | left in a WAL by a killed writer | 3     | one after another  |
      | 100     | left in a WAL by a killed writer | 2     | one after another  |

    Examples: at the same time
      | batches | state                            | opens | how                |
      | 25      | left in a WAL by a killed writer | 8     | at the same time   |
      | 100     | left in a WAL by a killed writer | 4     | at the same time   |
