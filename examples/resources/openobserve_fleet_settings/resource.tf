# Fleet settings need OpenObserve Enterprise v1.2.0 or later, with fleet
# management enabled (on by default; O2_FLEET_ENABLED=false turns it off). Declare them at most once per
# organization. Destroying them leaves the organization's settings as they are
# unless reset_on_destroy is set.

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

  # Destroying this resource leaves the settings on the server as they are. Set
  # this to have destroy restore the server's defaults instead.
  reset_on_destroy = false
}
