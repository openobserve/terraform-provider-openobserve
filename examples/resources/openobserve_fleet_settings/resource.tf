# Fleet settings need OpenObserve Enterprise v1.2.0 or later, with fleet
# management enabled (O2_FLEET_ENABLED=true). Declare them at most once per
# organization; destroying them resets the organization to the defaults.

resource "openobserve_fleet_settings" "this" {
  # Collectors on another version are marked outdated.
  target_collector_version = "0.163.1"

  # Configurations using these components cannot be published.
  restricted_components = ["exec", "file"]

  # What every fleet inherits; settings left out are the built-in defaults.
  fleet_defaults = {
    heartbeat_interval_secs = 30
    retention_days          = 14
  }
}
