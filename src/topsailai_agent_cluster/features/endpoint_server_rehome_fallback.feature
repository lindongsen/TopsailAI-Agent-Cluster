Feature: Endpoint fallback and automatic switch-back to the preferred Server

  An Endpoint configured with an ordered address list walks that list from the
  first entry on every reconnect, so a Server that stops answering is walked past
  without operator action. That makes fallback automatic in both directions: when
  the first Server fails the Endpoint moves to the second, and when the second
  fails it moves back to the first.

  A restored first Server also pulls the Endpoint back on its own: while the
  Endpoint is attached to another Server it probes the first configured address,
  and when that Server answers it closes the current link so the existing
  reconnect walks the list from the first entry again. The switch is on by
  default and can be turned off, in which case the Endpoint stays on the Server
  it reached.

  A Server that stops answering is not the same failure as a Server that goes
  away. A closed socket produces an immediate read error, so a build with no
  liveness detection still reconnects and the scenario would pass for the wrong
  reason. Only a Server that keeps its sockets open and stops replying proves
  that the Endpoint decided the Server was unhealthy.

  Scenario: an Endpoint falls back to the second Server when the first Server stops
    Given a real cluster in the endpoint-initiated channel direction with a second server behind a proxy
    And the endpoint holds a generation higher than the second server will assign
    When the primary server stops
    Then the second server reports the endpoint online
    And the second server accepts an inventory report from the endpoint
    And the endpoint reports the refused primary address as a failed attempt
    And the endpoint does not report a superseded connection

  Scenario: an Endpoint returns to the first Server when the second Server stops answering
    Given a real cluster in the endpoint-initiated channel direction with a second server behind a proxy and channel failback disabled
    And the endpoint holds a generation higher than the second server will assign
    And the primary server stops and the endpoint re-homes to the second server
    And the primary server is restored and answers health checks
    When the second server stops answering without closing its connections
    Then the endpoint reports the second server as unhealthy
    And the primary server reports the endpoint online

  Scenario: a restored first Server pulls the Endpoint back on its own
    Given a real cluster in the endpoint-initiated channel direction with a second server behind a proxy
    And the endpoint holds a generation higher than the second server will assign
    And the primary server stops and the endpoint re-homes to the second server
    When the primary server is restored and answers health checks
    Then the endpoint reports the failback decision
    And the primary server reports the endpoint online

  Scenario: a restored first Server does not pull the Endpoint back when failback is disabled
    Given a real cluster in the endpoint-initiated channel direction with a second server behind a proxy and channel failback disabled
    And the endpoint holds a generation higher than the second server will assign
    And the primary server stops and the endpoint re-homes to the second server
    When the primary server is restored and answers health checks
    Then the endpoint does not attempt a reconnect within the observation window
    And the second server still reports the endpoint online
