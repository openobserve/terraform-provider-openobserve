# On-call escalation policies need OpenObserve Enterprise v1.2.0 or later,
# with on-call enabled on the server.
#
# Every team has one policy, created with the team; this resource takes it
# over. Destroying the resource resets the policy to the server's whole-team
# ladder rather than deleting it.

resource "openobserve_oncall_escalation_policy" "payments" {
  team_id = openobserve_oncall_team.payments.id

  # Where rungs with the "webhook" channel post.
  destinations = [openobserve_alert_destination.payments_room.name]

  # P1: page whoever is on call in both rotations at once, then the lead by
  # name after 5 minutes, then the whole team after 15.
  rung {
    priority = 1
    channels = ["email", "sms", "voice", "webhook"]

    step {
      after_seconds = 0
      rotation_ids = [
        openobserve_oncall_schedule.payments.rotation[0].id,
        openobserve_oncall_schedule.payments.rotation[1].id,
      ]
    }
    step {
      after_seconds = 300
      # A user target must be a member of the team; referencing the member
      # resource creates the membership first.
      user_emails = [openobserve_oncall_team_member.lead.user_email]
    }
    step {
      after_seconds = 900
      whole_team    = true
    }
  }

  # P2: the primary rotation, then everyone on the secondary rotation.
  rung {
    priority = 2
    channels = ["email", "sms"]

    step {
      after_seconds = 0
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[0].id]
    }
    step {
      after_seconds            = 600
      everyone_in_rotation_ids = [openobserve_oncall_schedule.payments.rotation[1].id]
    }
  }

  # P3: email the primary rotation only.
  rung {
    priority = 3
    channels = ["email"]

    step {
      after_seconds = 0
      rotation_ids  = [openobserve_oncall_schedule.payments.rotation[0].id]
    }
  }

  # P4 and P5 have no rung, so they page nobody.

  # Hold P2 pages for up to two minutes while the AI SRE agent triages them,
  # and run it alongside P3 pages without holding them.
  l0 = {
    triage_budget_seconds = 120
    mode = {
      p2 = "gate"
      p3 = "parallel"
    }
  }
}
