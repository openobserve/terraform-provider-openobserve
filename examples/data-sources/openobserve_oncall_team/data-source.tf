# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# Look a team up by name (or by `id`) to page it from an alert.
data "openobserve_oncall_team" "payments" {
  name = "Payments"
}

output "payments_team_id" {
  value = data.openobserve_oncall_team.payments.id
}
