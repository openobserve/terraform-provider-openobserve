# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# Post the team's pages to its own room. Without this resource the team falls
# back to its escalation policy's destinations; destroying it restores that.
resource "openobserve_oncall_team_channel" "payments" {
  team_id      = openobserve_oncall_team.payments.id
  destinations = [openobserve_alert_destination.payments_room.name]
}

# A team that deliberately posts nowhere.
resource "openobserve_oncall_team_channel" "quiet" {
  team_id      = openobserve_oncall_team.quiet.id
  destinations = []
}
