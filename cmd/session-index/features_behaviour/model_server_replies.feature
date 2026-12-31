Feature: A model server that answers wrongly costs no work and is reported
  An embed run whose model server answers with an error, or with something
  that is not the vectors it asked for, stores no vector: the chunks stay
  pending for the next run, the run exits 1 and the complaint is kept in
  embed.last with the time, where status finds it. Vectors already stored stay.
  A summarize item the model refuses or answers with nothing is parked as
  failed with its reason; an item whose call never got an answer has no row
  and stays pending (summary_outcomes.feature). Search falls back to full text
  when the embedder is down and names the route "fts-fallback"; a mode that needs
  vectors fails and says why.

  The classes of a reply are the ones internal/provider defines (provider.go,
  "Error classes shared by all drivers"; ollama.go Summarize): HTTP 404, 408,
  429 and 5xx and a dropped connection are ErrDown (unreachable or refusing
  service: nothing is parked, the work stays pending); a reply that is not the
  vectors asked for is ErrBroken (failing systemically); a summarizer reply
  that cannot be read is an item failure "bad response", and an empty one the
  item failure "empty", which are parked.

  @S-MSV-01
  Scenario Outline: The embedding server answers with <reply>
    Given the archive is swept
    And the embedding server answers every request with <reply>
    When I run "embed"
    Then the exit code is 1
    And every chunk is still waiting for its vector
    And embed.last holds a UTC timestamp and the words "<words>"

    Examples:
      | reply        | words                                                        |
      | http 500     | embedded 0 chunks, rest stay pending                         |
      | not JSON     | every row in a batch of 3 failed                             |
      | wrong length | embedding dimension 384, expected 768                        |

  @S-MSV-08
  @gap
  Scenario Outline: The complaint of an embed run names the HTTP status <status> of a server that answered
    Given the archive is swept
    And the embedding server answers every request with http <status>
    When I run "embed"
    Then embed.last holds a UTC timestamp and the words "HTTP <status>"
    And embed.last does not say "unreachable"

    Examples:
      | status |
      | 500    |
      | 404    |

  @S-MSV-02
  Scenario: Once the embedding server answers properly again the next run embeds everything and clears the complaint
    Given the archive is swept
    And the embedding server answers every request with http 500
    And I run "embed"
    And the embedding server answers properly again
    When I run "embed"
    Then the exit code is 0
    And every chunk has its vector
    And there is no embed.last

  @S-MSV-03
  Scenario: Vectors stored before the embedding server went down are kept
    Given the archive is swept
    And the embedding server answers 1 request and then drops every connection
    When I run "embed --batch 1"
    Then the exit code is 1
    And 1 chunk has its vector
    And 2 chunks are still waiting for their vectors

  @S-MSV-04
  Scenario Outline: The summarizer answers with <reply>
    Given the archive is swept and embedded
    And the summarizer answers every request with <reply>
    When I run "summarize"
    Then the exit code is <code>
    And <failed> items are parked as failed, reason "<reason>"
    And <pending> items are still waiting for a summary

    Examples:
      | reply    | code | failed | reason       | pending |
      | empty    | 0    | 3      | empty        | 0       |
      | not JSON | 0    | 3      | bad response | 0       |

  @S-MSV-09
  Scenario Outline: A summarizer that answers HTTP <status> is in trouble itself: nothing is parked
    Given the archive is swept and embedded
    And the summarizer answers every request with http <status>
    When I run "summarize"
    Then the exit code is 1
    And standard error says once "HTTP <status>); remaining items stay pending"
    And the summaries table holds 0 failed rows
    And 3 items are still waiting for a summary

    Examples:
      | status |
      | 404    |
      | 408    |
      | 429    |
      | 500    |
      | 503    |

  @S-MSV-05
  Scenario: A summarizer that goes down after its first answer keeps that answer and leaves the rest pending
    Given the archive is swept and embedded
    And the summarizer answers 1 request and then drops every connection
    When I run "summarize"
    Then the exit code is 1
    And the summaries table holds 1 ok row
    And the summaries table holds 0 failed rows
    And 2 items are still waiting for a summary

  @S-MSV-06
  Scenario Outline: A <mode> search while the embedding server <state>
    Given the archive is swept and embedded
    And the embedding server <state>
    When I run "search zebrafish --mode <mode> --json"
    Then the exit code is <code>
    And the search route is "<route>"
    And the search <result>

    Examples:
      | mode   | state                                   | code | route        | result                                          |
      | auto   | drops every connection                  | 0    | fts-fallback | finds the session                               |
      | fts    | drops every connection                  | 0    | fts          | finds the session                               |
      | vector | drops every connection                  | 1    | none         | says "unreachable at"                           |
      | hybrid | answers every request with http 500     | 1    | none         | says "unreachable at"                           |
      | vector | answers every request with wrong length | 1    | none         | says "embedding dimension 384, expected 768"    |
      | vector | takes 5 seconds for every request       | 1    | none         | says "context deadline exceeded"                |

  @S-MSV-07
  Scenario: A full-text search never asks the embedding server
    Given the archive is swept and embedded
    And the model server forgets what it was asked
    When I run "search zebrafish --mode fts"
    Then the exit code is 0
    And the model server was sent 0 embed requests

  @S-MSV-10
  Scenario: A hook-started run whose summarizer is down still embeds, keeps the items pending and exits 0
    Given the archive is swept
    And the summarizer answers every request with down
    When I run "embed --summarize-budget 30s"
    Then the exit code is 0
    And every chunk has its vector
    And the summaries table holds 0 failed rows
    And 3 items are still waiting for a summary
    And standard error contains "remaining items stay pending"

  @S-MSV-11
  @gap
  Scenario: An automatic search whose embedder answers with something that is not JSON falls back to full text
    Given the archive is swept and embedded
    And the embedding server answers every request with not JSON
    When I run "search zebrafish --json"
    Then the exit code is 0
    And the search route is "fts-fallback"
