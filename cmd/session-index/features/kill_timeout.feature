Feature: A killed child that never exits cannot hang a test
  The stress and durability tests kill child processes at random. On the
  Windows VM that runs x64 under emulation, a child killed while it is still
  starting can stay alive for good, and waiting for it never returns. The
  helper therefore gives a killed child a fixed time to exit and then stops
  waiting.

  Scenario Outline: A child that <behaviour> is waited for with a <timeout>s timeout
    Given I have a <timeout>s timeout for the test
    And a child that <behaviour>
    When the child is killed
    Then the test did not time out
    And the child is reported as <report>

    Examples:
      | timeout | behaviour     | report          |
      | 1       | exits at once | exited normally |
      | 2       | never exits   | abandoned       |

  Scenario: The timeout the helper uses on Windows
    Given I have a 60s timeout for the test
    Then the helper's timeout for a killed child is that timeout
