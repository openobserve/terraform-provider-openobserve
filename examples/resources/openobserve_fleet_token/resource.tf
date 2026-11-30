# Enrollment tokens need OpenObserve Enterprise v1.2.0 or later, with fleet
# management enabled (on by default; O2_FLEET_ENABLED=false turns it off).

resource "openobserve_fleet" "edge" {
  name = "Edge nodes"
}

# A token that enrolls up to 50 collectors into the edge fleet, for 90 days.
# Every argument replaces the token, and the old one keeps its name after it
# is revoked, so bump the suffix in the name when changing the others.
resource "openobserve_fleet_token" "edge_helm" {
  name            = "edge-helm-v1"
  fleet_id        = openobserve_fleet.edge.fleet_id
  expires_in_days = 90
  max_uses        = 50
}

# Hand the secret to the collector install, for example as a Kubernetes secret.
output "edge_enrollment_token" {
  value     = openobserve_fleet_token.edge_helm.token
  sensitive = true
}
