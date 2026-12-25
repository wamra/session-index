Feature: Checking the model before a run, and loading it when it is cold
  Before an embed drain and before the summarize time limit starts, a run asks
  the model server whether the model is ready (loaded), cold (installed, not
  loaded), missing (not installed) or down (server unreachable). The check sends
  no text. A missing model or a server that is down leaves every item pending
  and is reported once; a cold model is loaded first in the warm-up modes auto
  and on. The scenarios here use a local Ollama server; the other drivers are
  covered in internal/provider.

  The summarizer model is gemma4:e4b; the embedding model is embeddinggemma.

  @S-RDY-01
  Scenario Outline: A summarize run with the model <state> and <what>
    Given the archive is swept and embedded
    And the summarizer model is <state>
    When I run "summarize"
    Then the exit code is <code>
    And the model server was sent <chats> summarize requests
    And the model server was asked to load the model <loads> times

    Examples:
      | state         | what                            | code | chats | loads |
      | loaded        | is used as it is                | 0    | 3     | 0     |
      | cold          | is loaded and then used         | 0    | 3     | 1     |
      | not installed | is never used and never loaded  | 1    | 0     | 0     |

  @S-RDY-02
  Scenario: A missing model sends nothing, parks nothing and says so once
    Given the archive is swept and embedded
    And the summarizer model is not installed
    When I run "summarize"
    Then the exit code is 1
    And standard error says once "summarize: model gemma4:e4b is not installed at the model server; remaining items stay pending"
    And the summaries table holds 0 ok rows
    And the summaries table holds 0 failed rows
    And 3 items are still waiting for a summary

  @S-RDY-03
  Scenario: A server that is down sends nothing, parks nothing and says so once
    Given the archive is swept and embedded
    And the model server is down
    When I run "summarize"
    Then the exit code is 1
    And standard error says once "summarize: ollama unreachable at"
    And the summaries table holds 0 failed rows
    And 3 items are still waiting for a summary

  @S-RDY-04
  Scenario Outline: The exit code follows the strictness of the run: <how> with the model <state>
    Given the archive is swept and embedded
    And the summarizer model is <state>
    When I run "<command>"
    Then the exit code is <code>
    And standard error says once "<message>"

    Examples:
      | how                    | command                       | state         | code | message                                                       |
      | started by hand        | summarize                     | not installed | 1    | model gemma4:e4b is not installed                             |
      | started by the hook    | embed --summarize-budget 30s  | not installed | 0    | model gemma4:e4b is not installed                             |

  @S-RDY-05
  @gap
  Scenario: A hook-started run with the model missing leaves the complaint where status can find it
    Given the archive is swept and embedded
    And the summarizer model is not installed
    When I run "embed --summarize-budget 30s"
    Then the exit code is 0
    And embed.last holds a UTC timestamp and the words "model gemma4:e4b is not installed"

  @S-RDY-06
  Scenario Outline: Warm-up mode <mode> with the summarizer model <state>
    Given the archive is swept and embedded
    And the config sets warmup.mode to "<mode>"
    And the summarizer model is <state>
    When I run "summarize"
    Then the exit code is 0
    And the model server was asked to load the model <loads> times
    And the model server was sent 3 summarize requests

    Examples:
      | mode | state  | loads |
      | auto | loaded | 0     |
      | auto | cold   | 1     |
      | on   | loaded | 1     |
      | on   | cold   | 1     |
      | off  | loaded | 0     |
      | off  | cold   | 0     |

  @S-RDY-07
  Scenario: A cold model is loaded exactly once, before the first summary
    Given the archive is swept and embedded
    And the summarizer model is cold
    When I run "summarize"
    Then the model server was asked to load the model 1 times
    And the model server saw the load before the first summarize request

  @S-RDY-08
  Scenario: The time limit starts after the warm-up
    Given the archive is swept and embedded
    And the summarizer model is cold and needs 3 seconds to load
    When I run "summarize --budget 2s"
    Then the exit code is 0
    And standard output does not hold "stopped at the budget"
    And the model server was sent 3 summarize requests

  @S-RDY-09
  Scenario: A load that does not finish within the warm-up time limit leaves the items pending
    Given the archive is swept and embedded
    And the config sets warmup.timeout_s to 10
    And the summarizer model is cold and needs 12 seconds to load
    When I run "summarize"
    Then the exit code is 1
    And standard error says once "did not finish loading in 10s"
    And the model server was sent 0 summarize requests
    And 3 items are still waiting for a summary

  @S-RDY-10
  Scenario: A run with nothing to summarize loads nothing
    Given the archive is swept and embedded
    And I run "summarize"
    And I run "embed"
    And the summarizer model is cold
    And the model server forgets what it was asked
    When I run "summarize"
    Then the exit code is 0
    And standard output contains "summarized 0 items"
    And the model server was asked nothing but the model list

  @S-RDY-11
  Scenario: The slices of a catch-up run do not repeat the check
    Given a session with 14 changed files
    And the archive is swept and embedded
    And the summarizer model is cold
    And the model server forgets what it was asked
    When I run "catch-up --force"
    Then the exit code is 0
    And the model server was asked to load the model 1 times
    And the model server was asked which models are loaded at most 2 times
    And the model server was sent 17 summarize requests

  @S-RDY-12
  Scenario: A missing embedding model sends nothing and keeps the chunks pending
    Given the archive is swept
    And the embedding model is not installed
    When I run "embed"
    Then the exit code is 1
    And standard error says once "embed: model embeddinggemma is not installed"
    And the model server was sent 0 embed requests
    And every chunk is still waiting for its vector
    And embed.last holds a UTC timestamp and the words "is not installed at"

  @S-RDY-13
  Scenario: A cold embedding model is not loaded by a separate request, its first batch loads it
    Given the archive is swept
    And the embedding model is cold
    When I run "embed"
    Then the exit code is 0
    And the model server was asked to load the model 0 times
    And every chunk has its vector

  @S-RDY-14
  Scenario: An embed run with nothing pending asks the server nothing
    Given the archive is swept and embedded
    And I run "embed"
    And the model server forgets what it was asked
    When I run "embed"
    Then the exit code is 0
    And the model server was asked nothing but the model list

  @S-RDY-15
  Scenario Outline: warmup.<key> accepts <value> and refuses what is out of range
    When I run "config set warmup.<key>=<value>"
    Then the exit code is <code>

    Examples:
      | key       | value     | code |
      | mode      | auto      | 0    |
      | mode      | on        | 0    |
      | mode      | off       | 0    |
      | mode      | sometimes | 1    |
      | timeout_s | 10        | 0    |
      | timeout_s | 900       | 0    |
      | timeout_s | 5         | 1    |
      | timeout_s | 901       | 1    |

  @S-RDY-16
  Scenario: The warm-up settings default to auto and 120 seconds
    When I run "config"
    Then standard output contains "\"mode\": \"auto\""
    And standard output contains "\"timeout_s\": 120"
