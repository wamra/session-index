Feature: How long a summarize run may work
  A summarize run started by the hook works for summarize.auto_budget_minutes
  (10 by default). A run started by hand works for the preset's manual limit
  unless --budget says otherwise. The environment variable
  SESSION_INDEX_SUMMARIZE_BUDGET beats both. When the time is up the run says
  so, exits 0 and leaves the rest pending.

  @S-TIM-01
  Scenario Outline: The hook-started run gets the default automatic time limit under <preset>
    Given the "<preset>" preset
    When the hook starts its detached run
    Then that run is given a summarize budget of "10m0s"

    Examples:
      | preset   |
      | standard |
      | full     |
      | custom   |

  @S-TIM-02
  Scenario: The lite preset keeps summaries off, so the hook-started run gets no budget
    Given the "lite" preset
    When the hook starts its detached run
    Then that run is given no summarize budget

  @S-TIM-03
  Scenario Outline: summarize.auto_budget_minutes sets the hook-started run's limit under <preset>
    Given the "<preset>" preset
    And I set "summarize.auto_budget_minutes=<minutes>" in the config
    When the hook starts its detached run
    Then that run is given a summarize budget of "<budget>"

    Examples:
      | preset   | minutes | budget  |
      | standard | 3       | 3m0s    |
      | full     | 25      | 25m0s   |
      | custom   | 1       | 1m0s    |

  @S-TIM-04
  Scenario: The lite preset ignores summarize.auto_budget_minutes
    Given the "lite" preset
    And I set "summarize.auto_budget_minutes=20" in the config
    When the hook starts its detached run
    Then that run is given no summarize budget

  @S-TIM-05
  Scenario: SESSION_INDEX_SUMMARIZE_BUDGET beats the setting for both kinds of run
    Given the "standard" preset
    And I set "summarize.auto_budget_minutes=3" in the config
    And SESSION_INDEX_SUMMARIZE_BUDGET is "2m"
    When the hook starts its detached run
    Then that run is given no summarize budget of its own
    And a summarize run started by hand has a budget of "2m0s"

  @S-TIM-06
  Scenario Outline: A summarize run started by hand has the manual limit of the <preset> preset
    Given the "<preset>" preset
    Then a summarize run started by hand has a budget of "<budget>"

    Examples:
      | preset   | budget  |
      | lite     | 10m0s   |
      | standard | 10m0s   |
      | full     | 30m0s   |
      | custom   | 10m0s   |

  @S-TIM-07
  Scenario: The real detached run is started with the limit in its environment
    Given the "standard" preset
    And I set "summarize.auto_budget_minutes=7" in the config
    And a transcript to ingest
    When the hook ingests it and starts the real embed run
    Then the started program is "embed"
    And the started program saw SESSION_INDEX_SUMMARIZE_BUDGET "7m0s"

  @S-TIM-08
  Scenario: When the budget ends the run says so, exits 0 and leaves the items pending
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    When I run "summarize --budget 1s"
    Then the exit code is 0
    And standard output contains "stopped at the budget of 1s; remaining items stay pending"
    And the summaries table holds 0 failed rows
    And 3 items are still waiting for a summary

  @S-TIM-09
  Scenario: A call that the run itself ended is not counted as a failed call
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    When I run "summarize --budget 1s"
    Then the metrics log counts 0 failed summarize calls

  @S-TIM-10
  Scenario: A call the model refused is counted as a failed call
    Given the archive is swept and embedded
    And the model refuses every summarize request with HTTP 400
    When I run "summarize"
    Then the metrics log counts 3 failed summarize calls

  @S-TIM-11
  @gap
  Scenario: A call already in flight when the budget ends is allowed to finish
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    When I run "summarize --budget 1s"
    Then standard output contains "summarized 1 items (0 failed)"
    And the summaries table holds 1 ok rows
    And 2 items are still waiting for a summary

  @S-TIM-12
  Scenario: --budget 0 puts no limit on the run
    Given the archive is swept and embedded
    When I run "summarize --budget 0"
    Then the exit code is 0
    And standard output contains "summarized 3 items (0 failed)"
    And standard output does not hold "stopped at the budget"

  @S-TIM-13
  Scenario: The hook-started run stops quietly at its budget
    Given the archive is swept and embedded
    And the model needs 2 seconds for every summarize request
    When I run "embed --summarize-budget 1s"
    Then the exit code is 0
    And standard output contains "stopped at the budget of 1s"
    And 3 items are still waiting for a summary

  @S-TIM-14
  Scenario: An explicit --budget beats the environment variable
    Given the archive is swept and embedded
    And SESSION_INDEX_SUMMARIZE_BUDGET is "1h"
    And the model needs 2 seconds for every summarize request
    When I run "summarize --budget 1s"
    Then standard output contains "stopped at the budget of 1s"
