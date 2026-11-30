# On-call as code: a complete team, from the people to the alert that pages
# them, plus an inbound integration for alerts raised by other tools.
#
# Requires OpenObserve Enterprise v1.2.0 or later. On-call is on by default
# (O2_ONCALL_ENABLED=false turns it off). The incident integration also needs
# O2_INCIDENTS_ENABLED=true, which is off by default; remove that resource if
# the server runs without it.
#
# The routing config is an organization-wide singleton: applying this sets the
# org's default team, and removing it clears the setting. Do not apply it in an
# org that already has a default team you want to keep.
#
# Credentials come from the environment: OPENOBSERVE_ENDPOINT,
# OPENOBSERVE_USERNAME, OPENOBSERVE_PASSWORD, OPENOBSERVE_ORG_ID.

terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "~> 1.8"
    }
  }
}

provider "openobserve" {}

variable "member_password" {
  description = "Initial password for the example users. It has to satisfy the server's password policy."
  type        = string
  sensitive   = true
  default     = "Change-Me#2026-oncall"
}

locals {
  people = {
    alice = "tf_sk_oncall_alice@example.com"
    bob   = "tf_sk_oncall_bob@example.com"
    carol = "tf_sk_oncall_carol@example.com"
  }
}

# --- the people ---------------------------------------------------------------

# A team member must be a user of the organization. The server refuses anyone
# else with "`x` is not a user of this organization; add them to the org before
# putting them on call".
resource "openobserve_user" "oncall" {
  for_each = local.people

  email      = each.value
  first_name = title(each.key)
  # Any role works for on-call. Roles other than admin need OpenFGA
  # (ZO_OPENFGA_ENABLED=true); without it the server refuses them.
  role     = "admin"
  password = var.member_password
}

# --- where pages are posted -----------------------------------------------------

resource "openobserve_alert_template" "oncall" {
  name = "tf_sk_oncall"
  type = "http"
  body = jsonencode({
    text = "{alert_name} on {stream_name}: {rows}"
  })
}

resource "openobserve_alert_destination" "oncall_room" {
  name     = "tf_sk_oncall_room"
  type     = "http"
  url      = "https://example.com/hooks/oncall"
  method   = "post"
  template = openobserve_alert_template.oncall.name
}

# --- the team -----------------------------------------------------------------

# Creating a team also creates its escalation policy on the server.
resource "openobserve_oncall_team" "payments" {
  name        = "tf_sk_payments"
  timezone    = "Europe/Berlin"
  description = "Checkout and payment services"
}

# One resource per person. Referencing the user resource orders the user
# before the membership.
resource "openobserve_oncall_team_member" "payments" {
  for_each = openobserve_user.oncall

  team_id    = openobserve_oncall_team.payments.id
  user_email = each.value.email
}

locals {
  # Built from the member resources, so Terraform adds a person to the team
  # before it puts them on a shift, and takes them off the shift before it
  # removes them from the team. The server refuses a shift member who is not
  # on the team.
  m = { for k, v in openobserve_oncall_team_member.payments : k => v.user_email }
}

# --- who is on call when -------------------------------------------------------

# A team has exactly one schedule. This resource takes over whatever the server
# made when the members joined (a generated "Primary" and "Secondary"), and
# writes the whole schedule whenever it differs. Every team member is on a
# rotation here, which
# keeps the server from re-slotting anyone outside Terraform.
resource "openobserve_oncall_schedule" "payments" {
  team_id = openobserve_oncall_team.payments.id
  # timezone unset: the schedule follows the team's (Europe/Berlin).

  rotation {
    id   = "primary"
    name = "Primary"

    # Weekly handover on Monday 09:00 Berlin time.
    shift_rule {
      name         = "Weekly"
      members      = [local.m.alice, local.m.bob, local.m.carol]
      shift_length = "168h"
      anchor       = "2026-01-05T09:00:00+01:00"
    }

    # Weekday business hours go to a fixed daytime rota instead. Higher
    # priority wins while both rules apply.
    shift_rule {
      name         = "Business hours"
      members      = [local.m.carol, local.m.alice]
      shift_length = "24h"
      anchor       = "2026-01-05T09:00:00+01:00"
      priority     = 10

      restriction {
        days       = ["mon", "tue", "wed", "thu", "fri"]
        start_time = "09:00"
        end_time   = "17:00"
      }
    }
  }

  rotation {
    id   = "secondary"
    name = "Secondary"

    shift_rule {
      members      = [local.m.bob, local.m.carol, local.m.alice]
      shift_length = "168h"
      anchor       = "2026-01-05T09:00:00+01:00"
    }
  }
}

# --- who is paged next ----------------------------------------------------------

# Also a singleton: this takes over the policy the server created with the
# team. Destroying it resets the team to the server's whole-team ladder.
#
# The rotation ids come from the schedule resource, not literals. That makes
# Terraform destroy this policy before the schedule, which the server requires:
# it refuses a schedule that drops a rotation a hand-edited policy still pages.
resource "openobserve_oncall_escalation_policy" "payments" {
  team_id      = openobserve_oncall_team.payments.id
  destinations = [openobserve_alert_destination.oncall_room.name]

  rung {
    priority = 1
    # sms, voice and slack each require email as well.
    channels = ["email", "sms", "webhook"]

    step {
      after_seconds = 0
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[0].id]
    }
    step {
      after_seconds = 300
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[1].id]
    }
    step {
      after_seconds = 900
      whole_team    = true
    }
  }

  rung {
    priority = 2
    channels = ["email"]

    step {
      after_seconds = 0
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[0].id]
    }
    step {
      after_seconds = 1800
      # A named person must be on the team: reference the member resource.
      user_emails = [local.m.alice]
    }
  }

  # P3 to P5 have no rung, so they page nobody.

  l0 = {
    triage_budget_seconds = 120
    mode = {
      p2 = "parallel"
    }
  }
}

# --- where the team's record of a page is posted --------------------------------

resource "openobserve_oncall_team_channel" "payments" {
  team_id      = openobserve_oncall_team.payments.id
  destinations = [openobserve_alert_destination.oncall_room.name]
}

# --- how alerts find the team -----------------------------------------------------

# Alerts that name no team are routed by ownership. Values are lowercase; a
# trailing * is a prefix claim.
resource "openobserve_oncall_ownership_rule" "checkout" {
  team_id    = openobserve_oncall_team.payments.id
  dimensions = { service = "tf-sk-checkout*" }
}

# Org-wide: what no alert and no rule claims goes here. While a team is the
# default the server refuses to delete it; referencing the team makes Terraform
# remove this first.
resource "openobserve_oncall_routing_config" "this" {
  default_team_id = openobserve_oncall_team.payments.id
}

# --- an alert that pages the team directly ---------------------------------------

resource "openobserve_stream" "payments" {
  name        = "tf_sk_oncall_logs"
  stream_type = "logs"
}

resource "openobserve_alert" "checkout_errors" {
  name         = "tf_sk_checkout_errors"
  stream_type  = "logs"
  stream_name  = openobserve_stream.payments.name
  destinations = [openobserve_alert_destination.oncall_room.name]
  priority     = 1

  # Names the team outright, ahead of ownership rules and the default team.
  # The server refuses to delete a team while an alert names it; the reference
  # makes Terraform delete this alert first. To keep the alert and retire the
  # team, set oncall_team = "" (removing the line keeps the server's value).
  oncall_team = openobserve_oncall_team.payments.id
  runbook_url = "https://example.com/runbooks/checkout-errors"

  query_condition {
    type = "sql"
    sql  = "SELECT count(*) AS total FROM \"tf_sk_oncall_logs\" WHERE level = 'error'"
  }

  trigger_condition {
    period    = 5
    operator  = ">="
    threshold = 50
    frequency = 1
    silence   = 10
  }
}

# --- alerts from other tools ------------------------------------------------------

# Needs O2_INCIDENTS_ENABLED=true. The server generates the token and the URL
# senders post to; both are sensitive.
resource "openobserve_incident_integration" "grafana" {
  name         = "tf_sk_grafana"
  source_type  = "grafana"
  destinations = [openobserve_alert_destination.oncall_room.name]

  # Change the value to rotate the token. The old one stops working at once.
  token_rotation_trigger = "2026-11-30"
}

output "team_id" {
  value = openobserve_oncall_team.payments.id
}

output "grafana_webhook_path" {
  description = "Join to the OpenObserve base URL and give it to Grafana's contact point."
  value       = openobserve_incident_integration.grafana.url
  sensitive   = true
}
