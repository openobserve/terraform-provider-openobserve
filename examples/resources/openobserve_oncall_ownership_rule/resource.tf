# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# Payments owns the checkout service wherever it runs.
resource "openobserve_oncall_ownership_rule" "checkout" {
  team_id = openobserve_oncall_team.payments.id
  dimensions = {
    service = "checkout"
  }
}

# A trailing `*` claims every value with that prefix. Dimension names other
# than `service` must be correlation field groups of the organization.
resource "openobserve_oncall_ownership_rule" "payment_db_hosts" {
  team_id = openobserve_oncall_team.payments.id
  dimensions = {
    host = "pay-db-*"
  }
}
