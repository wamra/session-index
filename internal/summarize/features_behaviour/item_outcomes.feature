Feature: What a summarize run does with an item that does not come out as a summary
  The archive of these scenarios holds one item of each kind: a tool output, a
  file change and a tool-result file. An item the model refuses, or answers
  with nothing, is parked as failed with its reason and the model that failed
  it. An item whose request timed out, or that was never sent because the
  server is down, is not parked: it stays pending for the next run.

  @S-OUT-20
  Scenario Outline: A <kind> item with a reply of <reply> is parked as failed with its reason and its model
    Given the archive of one item of each kind
    And a summarizer that gives "<reply>"
    When a run summarizes the <kind> items
    Then the run reports 1 failed and no error
    And the <kind> item has a failed row with reason "<reason>" and the model "stub:model-1" and no text
    And no <kind> item is waiting for a summary

    Examples:
      | kind   | reply   | reason   |
      | tool   | refused | http 400 |
      | change | refused | http 400 |
      | asset  | refused | http 400 |
      | tool   | empty   | empty    |
      | change | empty   | empty    |
      | asset  | empty   | empty    |

  @S-OUT-21
  Scenario Outline: An item whose request timed out stays pending, whatever its kind, and a streak of timeouts ends the run
    Given the archive of one item of each kind
    And a summarizer that gives "timeout"
    When a run summarizes the <kind> items
    Then the run stops because the provider keeps timing out, with 0 failed
    And the <kind> item has no summary row
    And 1 <kind> items are waiting for a summary

    Examples:
      | kind   |
      | tool   |
      | change |
      | asset  |

  @S-OUT-22
  Scenario: Items are not parked when the server is down
    Given the archive of one item of each kind
    And a summarizer that gives "down"
    When a run summarizes the tool items
    Then the run stops with the server being down
    And the tool item has no summary row
    And 1 tool items are waiting for a summary

  @S-OUT-23
  Scenario: A parked item is not asked again by a later run
    Given the archive of one item of each kind
    And a summarizer that gives "refused"
    And a run summarizes the tool items
    And a summarizer that gives "summary"
    When a run summarizes the tool items
    Then the summarizer was asked 0 times
    And the tool item has a failed row with reason "http 400" and the model "stub:model-1" and no text

  @S-OUT-24
  Scenario: A run that parked an item asks again once --retry-failed has released it
    Given the archive of one item of each kind
    And a summarizer that gives "refused"
    And a run summarizes the tool items
    And a summarizer that gives "summary"
    And the parked failures are released
    When a run summarizes the tool items
    Then the tool item has an ok row with the summary text
    And no tool item is waiting for a summary

  @S-TIM-20
  Scenario: A call the run itself ended is not counted as failed in the metrics
    Given the archive of one item of each kind
    When a call is cut off by the end of the run and another is refused by the model
    Then the metrics log holds 2 summarize calls of which 1 failed
