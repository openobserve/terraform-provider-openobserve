# Alert calibration needs OpenObserve Enterprise v1.2.0 or later, with
# O2_ALERT_CALIBRATION_ENABLED on (the default).

# Review the organization's alerts twice a day, over the last week of history.
resource "openobserve_alert_calibration_config" "this" {
  enabled           = true
  frequency_minutes = 720
  window_minutes    = 10080

  # Destroying this resource leaves the config on the server as it is. Set
  # this to have destroy restore the defaults instead: daily, over 30 days.
  reset_on_destroy = false
}
