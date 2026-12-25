Feature: What each driver can say about its model before any text is sent
  Every embedder and summarizer driver can say whether its model is ready
  (loaded, or nothing to load), cold (installed, not loaded), missing (the
  server does not have it) or down (the server cannot be reached), and can load
  it when that makes sense. The check sends no text and is never billable.
  Hosted OpenAI, Anthropic and Bedrock are never loaded and never billed.

  @S-RDY-20
  Scenario Outline: Ollama with the model <condition> is <state>
    Given an Ollama server where the model "gemma4:e4b" is <condition>
    When I ask the embedder and the summarizer of that model whether it is ready
    Then both say "<state>"
    And no request with a body was sent

    Examples:
      | condition                 | state   |
      | loaded                    | ready   |
      | installed but not loaded  | cold    |
      | loaded under another name | cold    |
      | not installed             | missing |
      | answering 500             | down    |
      | not running               | down    |
      | unable to say what is loaded | ready |

  @S-RDY-21
  Scenario Outline: LM Studio with the model <condition> is <state>
    Given an LM Studio server where the model "qwen/q3" is <condition>
    When I ask the embedder and the summarizer of that model whether it is ready
    Then both say "<state>"
    And no request with a body was sent
    And only the LM Studio model list was read

    Examples:
      | condition     | state   |
      | loaded        | ready   |
      | not loaded    | cold    |
      | not installed | missing |

  @S-RDY-22
  Scenario: A cold LM Studio model is loaded by one request that names it
    Given an LM Studio server where the model "qwen/q3" is not loaded
    When I ask the summarizer of that model to load it
    Then the server received one load request naming "qwen/q3"
    When I ask the embedder of that model to load it
    Then the server received 2 load requests

  @S-RDY-23
  Scenario Outline: A local OpenAI-compatible server <case> is ready, and loading sends nothing
    Given a local OpenAI-compatible server that <case>
    When I ask the summarizer of that model whether it is ready
    Then it says "ready"
    When I ask the summarizer of that model to load it
    Then no request with a body was sent

    Examples:
      | case                                  |
      | has no LM Studio model list           |
      | refuses the LM Studio model list      |
      | answers the LM Studio list with a page |

  @S-RDY-24
  Scenario: A local OpenAI-compatible server that is not running is down
    Given a local OpenAI-compatible server that is not running
    When I ask the summarizer of that model whether it is ready
    Then it says "down"

  @S-RDY-25
  Scenario: Hosted OpenAI is never loaded and the check is not billed
    Given hosted OpenAI whose model list answers 403 and whose chat and embedding endpoints would bill
    When I ask the embedder and the summarizer of that model whether it is ready
    Then both say "ready"
    When I ask them to load the model
    Then the server received only "GET /v1/models" requests, twice

  @S-RDY-26
  Scenario Outline: Anthropic answering <code> to its model list is <state>
    Given an Anthropic server answering <code> to its model list
    When I ask the summarizer of that model whether it is ready
    Then it says "<state>"
    When I ask the summarizer of that model to load it
    Then the server received only "GET /v1/models" requests, once

    Examples:
      | code | state |
      | 200  | ready |
      | 401  | ready |
      | 403  | ready |
      | 500  | down  |
      | 529  | down  |

  @S-RDY-27
  Scenario: Anthropic that is not running is down
    Given an Anthropic server that is not running
    When I ask the summarizer of that model whether it is ready
    Then it says "down"

  @S-RDY-28
  Scenario: Bedrock is ready and never makes a call, not even to load
    Given a Bedrock client that fails any call
    When I ask the embedder and the summarizer of that model whether it is ready
    Then both say "ready"
    When I ask them to load the model
    Then the Bedrock client was not called

  @S-RDY-29
  Scenario: Ollama loads a chat model with an empty chat request and loads an embedding model by using it
    Given an Ollama server where the model "gemma4:e4b" is installed but not loaded
    When I ask the summarizer of that model to load it
    Then the server received one chat request without messages for "gemma4:e4b" that keeps the model loaded and sets no options
    When I ask the embedder of that model to load it
    Then the server received 1 POST requests

  @S-RDY-30
  Scenario: A model that runs off this machine is refused by the check
    Given an Ollama server that lists "big:cloud" with a remote host
    When I ask the summarizer of "big:cloud" whether it is ready
    Then the answer is a refusal of a hosted model

  @S-RDY-31
  Scenario Outline: Warm-up mode <mode> with a driver that is <state>
    Given a driver that is <state>
    When the run prepares it with warm-up mode "<mode>"
    Then the driver was asked to load <loads> times
    And the run goes on with "<after>"

    Examples:
      | state   | mode | loads | after   |
      | ready   | auto | 0     | ready   |
      | ready   | on   | 1     | ready   |
      | ready   | off  | 0     | ready   |
      | cold    | auto | 1     | ready   |
      | cold    | on   | 1     | ready   |
      | cold    | off  | 0     | cold    |
      | missing | auto | 0     | missing |
      | missing | on   | 0     | missing |
      | missing | off  | 0     | missing |
      | down    | auto | 0     | down    |
      | down    | on   | 0     | down    |
      | down    | off  | 0     | down    |

  @S-RDY-32
  Scenario: A load that outlasts the time limit is reported as unfinished, not as a server that is down
    Given a driver that is cold and never finishes loading
    When the run prepares it with warm-up mode "auto" and a time limit of 50 ms
    Then the outcome is a load that did not finish
    And it is not reported as an unreachable server

  @S-RDY-33
  Scenario: A load that fails is reported as a failed load
    Given a driver that is cold and fails to load
    When the run prepares it with warm-up mode "on" and a time limit of 1000 ms
    Then the outcome is a load that did not finish

  @S-RDY-34
  Scenario: A model that is missing or down is reported with the model and the server
    Given a driver that is missing
    When the run gates it for model "m" at "http://h"
    Then the outcome names the missing model "m" at "http://h"
    Given a driver that is down
    When the run gates it for model "m" at "http://h"
    Then the outcome is an unreachable server

  @S-RDY-35
  Scenario: A model found cold is loaded once in this process and not asked about again
    Given a driver that is cold
    When the run gates it 3 times for model "m2" at "http://h"
    Then the driver was asked whether it is ready 1 times
    And the driver was asked to load 1 times

  @S-RDY-36
  Scenario: A driver that cannot say whether its model is ready is let through
    Given a driver without a readiness check
    When the run gates it for model "m" at "http://h"
    Then the outcome is that the run goes on
