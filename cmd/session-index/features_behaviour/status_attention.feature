Feature: Each thing status asks for goes away once its command has run
  `status` prints what needs attention, each with the command that fixes it
  (README "Status for dashboards"). Once its cause is gone the item is off the
  list: for most items the cause goes by running that command; "doctor" only
  helps to find why nothing was archived, and the item goes once a transcript
  line is archived again. Nothing archived for over three days is the
  threshold (72 hours), so two quiet days ask for nothing.

  @S-ATT-01
  Scenario Outline: <cause> is listed with "<command>" and is gone once <fix>
    Given <setup>
    When I run "status --json"
    Then an attention item says "<text>" and suggests "session-index <command>"
    When <fix>
    Then no attention item mentions "<text>"

    Examples:
      | cause                                  | setup                                              | text                                             | command                  | fix                                   |
      | chunks without vectors                 | the archive is swept                               | chunks are not embedded yet                      | embed                    | I run "embed"                         |
      | items without a summary                | the archive is swept and embedded                  | summaries are waiting for the local model        | summarize                | I run "summarize"                     |
      | summaries the model refused            | three summaries the model refused                  | summaries failed.                                | summarize --retry-failed | the model is retried and answers      |
      | a plaintext archive                    | the archive is swept                               | The archive is not encrypted.                    | encrypt                  | I encrypt the archive                 |
      | vectors of another embedding model     | an archive embedded with another embedding model   | embedded with a different model                  | rebuild-derived          | I run "rebuild-derived"               |
      | no transcript archived for four days   | an archive whose last transcript came four days ago | Nothing has been archived for over three days    | doctor                   | a new transcript line is archived     |

  @S-ATT-03
  @gap
  Scenario Outline: <cause> asks for "<command>" although the archive cannot be opened
    Given <setup>
    When I run "status --json"
    Then an attention item says "<text>" and suggests "session-index <command>"
    When <fix>
    Then no attention item mentions "<text>"

    Examples:
      | cause                      | setup                                                   | text                                                    | command           | fix                       |
      | a locked key               | an encrypted archive whose key is locked                | The archive key is locked on this machine.              | unlock            | I unlock the archive      |
      | an interrupted encrypt run | the archive is swept and an encrypt run was interrupted | An encrypt or decrypt run is active or was interrupted. | encrypt --recover | I run "encrypt --recover" |

  @S-ATT-02
  Scenario: An archive with nothing waiting asks for nothing but encryption
    Given the archive is swept and embedded
    And I run "summarize"
    And I run "embed"
    When I run "status --json"
    Then the only attention item says "The archive is not encrypted."

  @S-ATT-04
  Scenario: An archive whose last transcript came two days ago asks for nothing about the hooks
    Given an archive whose last transcript came two days ago
    When I run "status --json"
    Then no attention item mentions "Nothing has been archived"
