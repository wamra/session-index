Feature: Usage reports from the command line
  `session-index usage` reads the usage table of the archive and prices it at
  the list price. The archive of these scenarios holds one session, in
  project "work", with two API requests of one million input and one million
  output tokens each, both on 2026-01-02: one by the main thread on
  claude-opus-5-5 ($4 + $20) and one by an Explore agent on claude-haiku-4-5
  ($1 + $5).

  Scenario Outline: The report groups by <by>
    When I run "usage --own --json --by <by>"
    Then the exit code is 0
    And the report has <groups> groups
    And group 1 is "<first>" with 1 requests costing $<cost>
    And the total is 2 requests in 1 sessions costing $30

    Examples:
      | by          | groups | first                    | cost |
      | model       | 2      | claude-opus-5-5          | 24   |
      | family      | 2      | Opus                     | 24   |
      | agent       | 2      | main                     | 24   |
      | agent,model | 2      | main \| claude-opus-5-5  | 24   |

  Scenario Outline: Grouping by <by> puts both requests in one group
    When I run "usage --own --json --by <by>"
    Then the exit code is 0
    And the report has 1 groups
    And group 1 is "<key>" with 2 requests costing $30

    Examples:
      | by      | key                                  |
      | day     | 2026-01-02                           |
      | month   | 2026-01                              |
      | week    | 2025-12-29                           |
      | session | 33333333-3333-3333-3333-333333333333 |
      | project | work                                 |
      | kind    | main                                 |
      | part    | main                                 |
      | skill   | -                                    |
      | effort,part | - \| main                       |

  Scenario: Totals only
    When I run "usage --own --json --by none"
    Then the exit code is 0
    And the report has 0 groups
    And the total is 2 requests in 1 sessions costing $30

  Scenario Outline: The filter <filter> keeps <requests> requests
    When I run "usage --own --json <filter>"
    Then the exit code is 0
    And the total is <requests> requests in <sessions> sessions costing $<cost>

    Examples:
      | filter               | requests | sessions | cost |
      | --agent main         | 1        | 1        | 24   |
      | --agent explore      | 1        | 1        | 6    |
      | --model HAIKU        | 1        | 1        | 6    |
      | --model gpt          | 0        | 0        | 0    |
      | --project WOR        | 2        | 1        | 30   |
      | --project elsewhere  | 0        | 0        | 0    |
      | --session 3333       | 2        | 1        | 30   |
      | --session 2222       | 0        | 0        | 0    |
      | --kind main          | 2        | 1        | 30   |
      | --kind subagent      | 0        | 0        | 0    |
      | --since 2026-01-02   | 2        | 1        | 30   |
      | --since 2026-01-04   | 0        | 0        | 0    |
      | --until 2026-01-04   | 2        | 1        | 30   |
      | --until 2026-01-01   | 0        | 0        | 0    |
      | --profile default    | 2        | 1        | 30   |
      | --profile elsewhere  | 0        | 0        | 0    |

  Scenario Outline: The table shows at most --limit groups (<limit>)
    When I run "usage --own --by model --limit <limit>"
    Then the exit code is 0
    And standard output <has opus> "claude-opus-5-5"
    And standard output <has haiku> "claude-haiku-4-5"
    And standard output <has note> "groups shown; --limit 0 for all"
    And standard output contains "$30.00"

    Examples:
      | limit | has opus | has haiku     | has note      |
      | 1     | contains | does not hold | contains      |
      | 0     | contains | contains      | does not hold |
      | 30    | contains | contains      | does not hold |

  Scenario Outline: A report that cannot be made: <args>
    When I run "<args>"
    Then the exit code is <code>
    And standard output is empty
    And standard error contains "<message>"

    Examples:
      | args                          | code | message                              |
      | usage --by colour             | 2    | unknown dimension "colour"           |
      | usage extra                   | 2    | usage: unexpected argument "extra"   |
      | usage --since yesterday       | 2    | invalid --since "yesterday"          |
      | usage --until soon            | 2    | invalid --until "soon"               |
      | usage --no-such-flag          | 2    | flag provided but not defined        |
      | usage dashboard extra         | 2    |                                      |
      | usage dashboard --since never | 2    | invalid --since "never"              |
      | usage backfill extra          | 2    |                                      |
      | usage prices extra            | 2    |                                      |

  Scenario: The table by session shows the short id and the title of each session
    When I run "usage --own --by session"
    Then the exit code is 0
    And standard output contains "33333333 Okapi parser rename"
    And standard output contains "1 sessions; est. $ = Claude API list price"

  Scenario: The dashboard is written next to the archive unless a file is named
    When I run "usage dashboard --own"
    Then the exit code is 0
    And standard output names the file "usage-dashboard.html" next to the archive
    And that file contains "claude-opus-5-5"
    And that file contains "33333333-3333-3333-3333-333333333333"

  Scenario: Backfill reads every archived assistant line again
    When I run "usage backfill --full"
    Then the exit code is 0
    And standard output contains "usage backfill: read 4 assistant lines"
    And standard output contains "usage table has 2 rows"
