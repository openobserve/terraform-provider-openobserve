# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# One per organization: the team paged for whatever no alert's oncall_team
# and no ownership rule claims. Destroying it clears the setting.
resource "openobserve_oncall_routing_config" "this" {
  default_team_id = openobserve_oncall_team.platform.id
}
