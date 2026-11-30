# On-call needs OpenObserve Enterprise v1.2.0 or later, with on-call enabled
# (O2_ONCALL_ENABLED, on by default).

# Creating a team also creates its default escalation policy.
resource "openobserve_oncall_team" "payments" {
  name        = "Payments"
  timezone    = "Europe/Berlin" # defaults to UTC
  description = "Checkout, billing and the payment gateway"
}

# Page the team straight from an alert. The server refuses to delete a team
# that alerts still name; Terraform destroys or updates the alert first
# because it references the team.
resource "openobserve_alert" "checkout_errors" {
  name         = "checkout-errors"
  stream_type  = "logs"
  stream_name  = "checkout"
  destinations = [openobserve_alert_destination.slack.name]
  oncall_team  = openobserve_oncall_team.payments.id

  query_condition {
    type = "sql"
    sql  = "SELECT count(*) AS total FROM \"checkout\" WHERE level = 'error'"
  }

  trigger_condition {
    period    = 5
    operator  = ">="
    threshold = 10
    frequency = 1
    silence   = 10
  }
}
