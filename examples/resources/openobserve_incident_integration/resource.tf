# Incident integrations need OpenObserve Enterprise v1.2.0 or later, with
# incidents enabled on the server (O2_INCIDENTS_ENABLED=true).

# An inbound alert source for Grafana: its alerts open or join incidents, and
# the on-call channel hears about them.
resource "openobserve_incident_integration" "grafana" {
  name         = "Grafana production"
  source_type  = "grafana"
  destinations = [openobserve_alert_destination.oncall.name]

  # Change this to issue a new token; the old one stops working at once.
  token_rotation_trigger = "2026-11-30"
}

# Point Grafana's contact point at this URL, joined to the OpenObserve base
# URL. It carries the token, so it is sensitive.
output "grafana_webhook_path" {
  value     = openobserve_incident_integration.grafana.url
  sensitive = true
}
