Feature: What a catch-up run does and records when things go wrong
  `catch-up` sweeps, embeds every pending chunk, summarizes with the time
  left and embeds the new summaries. It exits 0 when it ran, stopped early or
  had nothing to do, and 1 only on a real error: the archive cannot be opened,
  the embedder or the summarizer failing, the sweep failing. catchup.last holds
  the result (ran, skipped or error) and the counts (reference "Catch-up when
  idle").

  @S-CUP-01
  Scenario Outline: catch-up when <condition>
    Given <setup>
    When I run "catch-up --force"
    Then the exit code is <code>
    And catchup.last says the run "<result>" with <summarized> summarized items
    And <after>

    Examples:
      | condition                         | setup                                                   | code | result | summarized | after                                         |
      | the embedding server answers with something that is not JSON | the archive is swept and the embedding server answers with not JSON | 1 | error | 0 | every chunk is still waiting for its vector |
      | the summarizer refuses every item | the archive is swept and the summarizer refuses          | 0    | ran    | 0          | the summaries table holds 3 failed rows       |
      | a transcript grew since the sweep | the archive is swept and the transcript grew             | 0    | ran    | 3          | a full-text search for "pelican" finds 1 session |

  @S-CUP-02
  @gap
  Scenario Outline: catch-up when <condition> is an error
    Given <setup>
    When I run "catch-up --force"
    Then the exit code is 1
    And catchup.last says the run "error" with 0 summarized items
    And <after>

    Examples:
      | condition                    | setup                                                 | after                                       |
      | the embedding server is down | the archive is swept and the embedding server is down | every chunk is still waiting for its vector |
      | the summarizer is down       | the archive is swept and the summarizer is down       | 3 items are still waiting for a summary     |
