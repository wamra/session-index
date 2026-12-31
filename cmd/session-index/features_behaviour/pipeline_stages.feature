Feature: What search and status show at each stage of the pipeline
  A session goes through three stages: archived (swept: searchable by full
  text), embedded (searchable by meaning) and summarized (its changed files and
  tool outputs get a summary, which is searchable once it is embedded too). The
  word "zorblax" appears only in the summaries the model writes; "zebrafish"
  appears in the transcript. Search by full text never needs a vector; search
  by meaning finds only what has one.

  @S-STG-01
  Scenario Outline: After <stage>, status counts <embedded> of <chunks> chunks embedded and <pending> summaries pending
    Given <stage>
    When I run "status --json"
    Then the status count "chunks" is <chunks>
    And the status count "chunks_embedded" is <embedded>
    And the status count "summaries_pending" is <pending>
    And the status count "summaries_done" is <done>

    Examples:
      | stage                                          | chunks | embedded | pending | done |
      | the archive is swept                           | 3      | 0        | 3       | 0    |
      | the archive is swept and embedded              | 3      | 3        | 3       | 0    |
      | the archive is summarized                      | 6      | 3        | 0       | 3    |
      | the archive is summarized and embedded again   | 6      | 6        | 0       | 3    |

  @S-STG-02
  Scenario Outline: A <mode> search for "<query>" after <stage> <finds>
    Given <stage>
    When I run "search <query> --mode <mode> --json"
    Then the exit code is 0
    And the search <finds>

    Examples:
      | stage                                        | mode   | query     | finds                 |
      | the archive is swept                         | fts    | zebrafish | finds the session     |
      | the archive is swept                         | vector | zebrafish | finds nothing         |
      | the archive is swept and embedded            | vector | zebrafish | finds the session     |
      | the archive is swept and embedded            | fts    | zorblax   | finds nothing         |
      | the archive is summarized                    | fts    | zorblax   | finds the session     |
      | the archive is summarized                    | hybrid | zorblax   | finds the session     |

  @S-STG-03
  @gap
  Scenario: An automatic search of an archive with no vectors yet still finds the text
    Given the archive is swept
    When I run "search zebrafish --json"
    Then the exit code is 0
    And the search finds the session

  @S-STG-04
  Scenario Outline: Under the <preset> preset the hook-started run summarizes <what>
    Given the "<preset>" preset
    And the archive is swept and embedded
    When I run "embed --summarize-budget 30s"
    Then the exit code is 0
    And the model server was sent <sent> summarize requests
    And the summaries table holds <sent> ok rows

    Examples:
      | preset   | what                                         | sent |
      | lite     | nothing                                      | 0    |
      | standard | the changed file and the tool-result file    | 2    |
      | full     | every item                                   | 3    |
