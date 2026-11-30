# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

data "openobserve_oncall_teams" "all" {}

output "team_ids_by_name" {
  value = { for t in data.openobserve_oncall_teams.all.teams : t.name => t.id }
}
