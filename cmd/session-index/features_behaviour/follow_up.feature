Feature: Work that follows a run
  After an ingest the hook starts the embed run, which embeds the new chunks,
  summarizes for its time limit and embeds the summaries it wrote. Only one
  summarize and one embed run at a time; a second one stays out of the way.

  @S-FOL-01
  Scenario: After an ingest the hook starts the detached embed
    Given a transcript to ingest
    When the hook ingests it asking for an embed
    Then the detached embed was started once

  @S-FOL-02
  Scenario: An ingest that does not ask for an embed starts none
    Given a transcript to ingest
    When the hook ingests it without asking for an embed
    Then the detached embed was started 0 times

  @S-FOL-03
  Scenario: A transcript with nothing new still starts the embed that picks up leftovers
    Given a transcript to ingest
    And the hook ingests it asking for an embed
    When the hook ingests it asking for an embed
    Then the detached embed was started twice

  @S-FOL-04
  Scenario: The summaries a hook-started run writes are embedded in the same run
    Given the archive is swept and embedded
    When I run "embed --summarize-budget 30s"
    Then the exit code is 0
    And standard output contains "0 chunks pending"
    And the summaries table holds 3 ok rows
    And every chunk has its vector

  @S-FOL-05
  Scenario: A second summarize run skips quietly while one is running
    Given the archive is swept and embedded
    And another summarize run holds the summarize lock
    When I run "summarize"
    Then the exit code is 0
    And standard error contains "another summarize is running"
    And the model server was sent 0 summarize requests

  @S-FOL-06
  Scenario: A second embed run skips quietly while one is running
    Given the archive is swept
    And another embed run holds the embed lock
    When I run "embed"
    Then the exit code is 0
    And the model server was sent 0 embed requests
    And every chunk is still waiting for its vector

  @S-FOL-07
  Scenario: An embed run picks up the summaries a manual summarize left without vectors
    Given the archive is swept and embedded
    And I run "summarize"
    And the summaries have no vectors yet
    When I run "embed"
    Then the exit code is 0
    And every chunk has its vector

  @S-FOL-08
  Scenario: A catch-up run picks up leftover summaries without any new ingest
    Given the archive is swept and embedded
    And I run "summarize"
    And the summaries have no vectors yet
    When I run "catch-up --force"
    Then the exit code is 0
    And every chunk has its vector

  @S-FOL-09
  @gap
  Scenario: A manual summarize run embeds the summaries it wrote
    Given the archive is swept and embedded
    When I run "summarize"
    Then every chunk has its vector

  @S-FOL-10
  Scenario: When the embedding model is gone the summaries wait for their vectors
    Given the archive is swept and embedded
    And the embedding model is not installed
    When I run "embed --summarize-budget 30s"
    Then the summaries table holds 3 ok rows
    And the summaries have no vectors yet
    And embed.last holds a UTC timestamp and the words "is not installed at"
