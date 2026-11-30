# Fleets need OpenObserve Enterprise v1.2.0 or later, with fleet management
# enabled (on by default; O2_FLEET_ENABLED=false turns it off).

# A fleet for the edge nodes, whose collectors heartbeat more often than the
# organization default and are kept forever once offline.
resource "openobserve_fleet" "edge" {
  name = "Edge nodes"

  settings = {
    heartbeat_interval_secs = 15
    retention_days          = 0

    # A stricter health gate for rollouts that verify each phase.
    gate = {
      observe_secs = 300
      window_secs  = 120
      pass_percent = 99
    }
  }
}

# A fleet that inherits every organization default.
resource "openobserve_fleet" "staging" {
  name = "Staging"
}
