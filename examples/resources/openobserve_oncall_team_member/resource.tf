# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# Every member must be a user of the organization.
resource "openobserve_oncall_team_member" "payments" {
  for_each = toset([
    "alice@example.com",
    "bob@example.com",
  ])

  team_id    = openobserve_oncall_team.payments.id
  user_email = each.value
}
