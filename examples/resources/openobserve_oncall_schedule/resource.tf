# On-call schedules need OpenObserve Enterprise v1.2.0 or later, with on-call
# enabled (the default; O2_ONCALL_ENABLED=false turns it off).

resource "openobserve_oncall_team" "payments" {
  name     = "Payments"
  timezone = "Europe/Berlin"
}

# Everyone on a shift rule must be a member of the team first. Referencing the
# member resources below makes Terraform add them before the schedule.
resource "openobserve_oncall_team_member" "payments" {
  for_each = toset(["alice@example.com", "bob@example.com", "carol@example.com"])

  team_id    = openobserve_oncall_team.payments.id
  user_email = each.key
}

locals {
  alice = openobserve_oncall_team_member.payments["alice@example.com"].user_email
  bob   = openobserve_oncall_team_member.payments["bob@example.com"].user_email
  carol = openobserve_oncall_team_member.payments["carol@example.com"].user_email
}

# The team's one schedule. Creating it replaces the rotations the server
# generated when the members joined. `timezone` is left unset, so the schedule
# follows the team's timezone.
resource "openobserve_oncall_schedule" "payments" {
  team_id = openobserve_oncall_team.payments.id

  # Escalation policies page rotations by id, for example
  # openobserve_oncall_schedule.payments.rotation[0].id.
  rotation {
    id   = "primary"
    name = "Primary"

    # Working hours: a daily handover at 09:00 on weekdays.
    shift_rule {
      name         = "Working hours"
      members      = [local.alice, local.bob]
      shift_length = "24h"
      anchor       = "2026-01-05T09:00:00+01:00"
      priority     = 1

      restriction {
        days       = ["mon", "tue", "wed", "thu", "fri"]
        start_time = "09:00"
        end_time   = "18:00"
      }
    }

    # Everything else: weekly, Monday 09:00 to Monday 09:00.
    shift_rule {
      name         = "Out of hours"
      members      = [local.carol, local.alice, local.bob]
      shift_length = "168h"
      anchor       = "2026-01-05T09:00:00+01:00"
    }
  }

  rotation {
    id   = "secondary"
    name = "Secondary"

    # The out-of-hours roster, one shift behind, so out of hours the secondary
    # is never the person who is primary.
    shift_rule {
      members      = [local.carol, local.alice, local.bob]
      shift_length = "168h"
      anchor       = "2025-12-29T09:00:00+01:00"
    }
  }
}
