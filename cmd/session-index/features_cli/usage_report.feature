Feature: Usage reports from the command line
  `session-index usage` reads the usage table of the archive and prices it at
  the list price. The archive of these scenarios holds two sessions. All
  requests have one million input and one million output tokens.

  Session 3333... in project "work", on 2026-01-02: one request by the main
  thread on claude-opus-5-5 ($4 + $20 = $24) and one by an Explore agent on
  claude-haiku-4-5 ($1 + $5 = $6).

  Session 4444... in project "side", at 2026-02-10 00:00:00: one request by
  the main thread on claude-sonnet-4-5 ($3 + $15 = $18).

  Groups of a time dimension come oldest first, other groups by cost, the
  most expensive first.

  Scenario Outline: The report groups by <by>
    When I run "usage --own --json --by <by>"
    Then the exit code is 0
    And the report has 3 groups
    And group 1 is "<first>" with 1 requests costing $24
    And group 2 is "<second>" with 1 requests costing $18
    And group 3 is "<third>" with 1 requests costing $6
    And the total is 3 requests in 2 sessions costing $48

    Examples:
      | by          | first                   | second                    | third                        |
      | model       | claude-opus-5-5         | claude-sonnet-4-5         | claude-haiku-4-5             |
      | family      | Opus                    | Sonnet                    | Haiku                        |
      | agent,model | main \| claude-opus-5-5 | main \| claude-sonnet-4-5 | Explore \| claude-haiku-4-5  |

  Scenario Outline: Grouping by <by> tells the two sessions apart
    When I run "usage --own --json --by <by>"
    Then the exit code is 0
    And the report has 2 groups
    And group <work> is "<work key>" with 2 requests costing $30
    And group <side> is "<side key>" with 1 requests costing $18
    And the total is 3 requests in 2 sessions costing $48

    Examples:
      | by      | work | work key                             | side | side key                             |
      | day     | 1    | 2026-01-02                           | 2    | 2026-02-10                           |
      | week    | 1    | 2025-12-29                           | 2    | 2026-02-09                           |
      | month   | 1    | 2026-01                              | 2    | 2026-02                              |
      | session | 1    | 33333333-3333-3333-3333-333333333333 | 2    | 44444444-4444-4444-4444-444444444444 |
      | project | 1    | work                                 | 2    | side                                 |

  Scenario: Grouping by agent tells the main thread from the Explore agent
    When I run "usage --own --json --by agent"
    Then the exit code is 0
    And the report has 2 groups
    And group 1 is "main" with 2 requests costing $42
    And group 2 is "Explore" with 1 requests costing $6

  Scenario Outline: Grouping by <by> puts every request in one group
    When I run "usage --own --json --by <by>"
    Then the exit code is 0
    And the report has 1 groups
    And group 1 is "<key>" with 3 requests costing $48

    Examples:
      | by          | key       |
      | kind        | main      |
      | part        | main      |
      | skill       | -         |
      | effort,part | - \| main |

  Scenario: Totals only
    When I run "usage --own --json --by none"
    Then the exit code is 0
    And the report has 0 groups
    And the total is 3 requests in 2 sessions costing $48

  Scenario Outline: The filter <filter> keeps <requests> requests
    When I run "usage --own --json <filter>"
    Then the exit code is 0
    And the total is <requests> requests in <sessions> sessions costing $<cost>

    Examples:
      | filter               | requests | sessions | cost |
      | --agent main         | 2        | 2        | 42   |
      | --agent explore      | 1        | 1        | 6    |
      | --model HAIKU        | 1        | 1        | 6    |
      | --model gpt          | 0        | 0        | 0    |
      | --project WOR        | 2        | 1        | 30   |
      | --project side       | 1        | 1        | 18   |
      | --project elsewhere  | 0        | 0        | 0    |
      | --session 3333       | 2        | 1        | 30   |
      | --session 4444       | 1        | 1        | 18   |
      | --session 2222       | 0        | 0        | 0    |
      | --kind main          | 3        | 2        | 48   |
      | --kind subagent      | 0        | 0        | 0    |
      | --profile default    | 3        | 2        | 48   |
      | --profile elsewhere  | 0        | 0        | 0    |

  Scenario Outline: <filter> is a date bound that keeps <requests> requests
    --since keeps usage from the first instant of the day on, --until keeps
    usage before the first instant of the day. The request of session 4444...
    was made at exactly 2026-02-10 00:00:00.

    When I run "usage --own --json <filter>"
    Then the exit code is 0
    And the total is <requests> requests in <sessions> sessions costing $<cost>

    Examples:
      | filter                                | requests | sessions | cost |
      | --since 2026-01-02                    | 3        | 2        | 48   |
      | --since 2026-01-03                    | 1        | 1        | 18   |
      | --since 2026-02-10                    | 1        | 1        | 18   |
      | --since 2026-02-11                    | 0        | 0        | 0    |
      | --until 2026-02-11                    | 3        | 2        | 48   |
      | --until 2026-02-10                    | 2        | 1        | 30   |
      | --until 2026-01-03                    | 2        | 1        | 30   |
      | --until 2026-01-02                    | 0        | 0        | 0    |
      | --since 2026-01-03 --until 2026-02-10 | 0        | 0        | 0    |
      | --since 2026-02-10 --until 2026-02-11 | 1        | 1        | 18   |

  Scenario Outline: The table shows at most --limit groups (<limit>)
    When I run "usage --own --by model --limit <limit>"
    Then the exit code is 0
    And standard output <has opus> "claude-opus-5-5"
    And standard output <has sonnet> "claude-sonnet-4-5"
    And standard output <has haiku> "claude-haiku-4-5"
    And standard output <has note> "groups shown; --limit 0 for all"
    And standard output contains "$48.00"

    Examples:
      | limit | has opus | has sonnet    | has haiku     | has note      |
      | 1     | contains | does not hold | does not hold | contains      |
      | 2     | contains | contains      | does not hold | contains      |
      | 3     | contains | contains      | contains      | does not hold |
      | 0     | contains | contains      | contains      | does not hold |
      | 30    | contains | contains      | contains      | does not hold |

  Scenario Outline: A report that cannot be made: <args>
    When I run "<args>"
    Then the exit code is 2
    And standard output is empty
    And standard error contains "<message>"

    Examples:
      | args                          | message                            |
      | usage --by colour             | unknown dimension "colour"         |
      | usage extra                   | usage: unexpected argument "extra" |
      | usage --since yesterday       | invalid --since "yesterday"        |
      | usage --until soon            | invalid --until "soon"             |
      | usage --no-such-flag          | flag provided but not defined      |
      | usage dashboard --since never | invalid --since "never"            |

  Scenario: The table by session shows the short id and the title of each session
    When I run "usage --own --by session"
    Then the exit code is 0
    And standard output contains "33333333 Okapi parser rename"
    And standard output contains "44444444 Wombat cache tuning"
    And standard output contains "2 sessions; est. $ = Claude API list price"

  Scenario: The dashboard is written next to the archive unless a file is named
    When I run "usage dashboard --own"
    Then the exit code is 0
    And standard output names the file "usage-dashboard.html" next to the archive
    And that file contains "claude-opus-5-5"
    And that file contains "33333333-3333-3333-3333-333333333333"
    And that file contains "44444444-4444-4444-4444-444444444444"

  Scenario: Backfill reads every archived assistant line again
    When I run "usage backfill --full"
    Then the exit code is 0
    And standard output contains "usage backfill: read 5 assistant lines"
    And standard output contains "usage table has 3 rows"
