# Alert calibration needs OpenObserve Enterprise v1.2.0 or later, with
# O2_ALERT_CALIBRATION_ENABLED on (the default).

# Review the organization's alerts twice a day, over the last week of history.
# Destroying this resource restores the defaults: daily, over 30 days.
resource "openobserve_alert_calibration_config" "this" {
  enabled           = true
  frequency_minutes = 720
  window_minutes    = 10080
}
