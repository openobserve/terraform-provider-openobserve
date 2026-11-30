---
page_title: "On-call"
subcategory: "Guides"
description: |-
  Teams, schedules, escalation policies, and routing alerts and external sources to the right people.
---

# On-call

OpenObserve Enterprise v1.2.0 ships on-call: teams of people, a schedule that
says who is on call when, an escalation policy that says who gets paged next if
nobody answers, and routing that decides which team a page goes to. This
provider manages all of it, so the whole rota lives next to the alerts that
page it.

On-call is on by default on Enterprise (`O2_ONCALL_ENABLED`). Against an
open-source or older server, or with on-call switched off, every resource here
returns a diagnostic saying so.

## The pieces

| Resource | One per | What it holds |
|---|---|---|
| `openobserve_oncall_team` | team | Name, timezone, description |
| `openobserve_oncall_team_member` | person on a team | The membership; every member must be a user of the organization |
| `openobserve_oncall_schedule` | team | Rotations, their shift rules, and working-hours restrictions |
| `openobserve_oncall_escalation_policy` | team | Per priority: the steps, who each step pages, and on which channels |
| `openobserve_oncall_team_channel` | team | The destinations a team's pages post to |
| `openobserve_oncall_ownership_rule` | rule | A team's claim on services or other dimensions |
| `openobserve_oncall_routing_config` | organization | The default team, paged when nothing else matches |

Creating a team also creates its escalation policy, and every team has exactly
one schedule. `openobserve_oncall_schedule` and
`openobserve_oncall_escalation_policy` therefore take over what the server made
rather than creating something new, and destroying them puts the team back to
an empty schedule and the server's whole-team ladder.

## A complete team

```hcl
resource "openobserve_oncall_team" "payments" {
  name     = "Payments"
  timezone = "Europe/Berlin"
}

resource "openobserve_oncall_team_member" "payments" {
  for_each = toset(["alice@example.com", "bob@example.com", "carol@example.com"])

  team_id    = openobserve_oncall_team.payments.id
  user_email = each.key
}

locals {
  members = [for m in openobserve_oncall_team_member.payments : m.user_email]
}

resource "openobserve_oncall_schedule" "payments" {
  team_id = openobserve_oncall_team.payments.id

  rotation {
    id   = "primary"
    name = "Primary"

    shift_rule {
      members      = local.members
      shift_length = "168h" # weekly handover
      anchor       = "2026-01-05T09:00:00+01:00"
    }
  }
}

resource "openobserve_oncall_escalation_policy" "payments" {
  team_id = openobserve_oncall_team.payments.id

  rung {
    priority = 1
    channels = ["email", "sms", "voice"]

    step {
      after_seconds = 0
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[0].id]
    }
    step {
      after_seconds = 900
      whole_team    = true
    }
  }
}
```

Build the shift rules' `members` from the member resources, as above. That
makes Terraform add a person to the team before it puts them on a shift, which
the server requires, and remove them from the shift before it removes them from
the team. Adding a member also lets the server slot them into its rotations on
its own; when the schedule lists its members explicitly, the same apply writes
the schedule back the way it is configured.

The policy names rotations by the `id` you give them in the schedule. Reference
them through the schedule resource, as above, so that Terraform also destroys
the policy before the schedule: the server refuses a schedule change that drops
a rotation a policy still pages.

## Paging a team from an alert

An alert can name the team it pages:

```hcl
resource "openobserve_alert" "checkout_errors" {
  name        = "checkout-errors"
  stream_type = "logs"
  stream_name = "app_logs"
  oncall_team = openobserve_oncall_team.payments.id

  query_condition {
    type = "sql"
    sql  = "SELECT count(*) AS total FROM \"app_logs\" WHERE service = 'checkout' AND level = 'error'"
  }

  trigger_condition {
    period    = 5
    operator  = ">="
    threshold = 50
    frequency = 1
  }
}
```

An alert that names no team is routed by ownership rules, and what no rule
claims goes to the organization's default team:

```hcl
resource "openobserve_oncall_ownership_rule" "checkout" {
  team_id    = openobserve_oncall_team.payments.id
  dimensions = { service = "checkout" }
}

resource "openobserve_oncall_routing_config" "this" {
  default_team_id = openobserve_oncall_team.payments.id
}
```

The server refuses to delete a team that is still the default or that an alert
names. Referencing the team, as here, makes Terraform remove those first.

## Alerts from other tools

`openobserve_incident_integration` gives Grafana, Alertmanager, or any tool
that can post a webhook an endpoint that opens or joins incidents. It needs
`O2_INCIDENTS_ENABLED=true` on the server.

```hcl
resource "openobserve_incident_integration" "grafana" {
  name         = "Grafana production"
  source_type  = "grafana"
  destinations = [openobserve_alert_destination.oncall.name]
}

output "grafana_webhook_path" {
  value     = openobserve_incident_integration.grafana.url
  sensitive = true
}
```

The `token` and `url` are generated by the server and kept as sensitive values.
Change `token_rotation_trigger` to rotate the token; senders then need the new
URL.

## Importing an existing rota

Every resource here imports, so a rota built in the UI can be brought under
Terraform without paging anyone:

```shell
terraform import openobserve_oncall_team.payments default/<team_id>
terraform import 'openobserve_oncall_team_member.payments["alice@example.com"]' default/<team_id>/alice@example.com
terraform import openobserve_oncall_schedule.payments default/<team_id>
terraform import openobserve_oncall_escalation_policy.payments default/<team_id>
```

The team ID is in the team's URL in the UI, or in the
`openobserve_oncall_teams` data source.
