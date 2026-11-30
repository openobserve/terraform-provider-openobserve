# On-call

Teams of people, a schedule that says who is on call when, an escalation
policy that says who is paged next, and routing that decides which team a
page goes to. Seven resources model it, plus `openobserve_incident_integration`
for alerts raised by other tools.

Verified against a live OpenObserve Enterprise v1.2.0 server and the server
source at that tag.

## Edition and flags come first

| Feature | Needs | When missing |
|---|---|---|
| Everything `openobserve_oncall_*`, and the three on-call data sources | Enterprise v1.2.0+, `O2_ONCALL_ENABLED` (default **true**) | The routes are not registered, so every path answers a bare 404. The provider tells that apart from a missing object (on-call handlers always send a JSON body) and names the requirement. The title varies by resource: `On-call requires OpenObserve Enterprise v1.2.0 or later with on-call enabled` (teams, members, channel, ownership, routing, team data sources), `On-call schedules require ...` (schedule, presets), `On-call requires OpenObserve Enterprise v1.2.0 or later` (policy). Match on `requires OpenObserve Enterprise v1.2.0` |
| `openobserve_incident_integration` | Enterprise v1.2.0+, `O2_INCIDENTS_ENABLED=true` (default **false**) | Open source: the routes exist and answer `403 Not Supported`; the provider says `Incident integrations require OpenObserve Enterprise v1.2.0 or later`. Enterprise with the flag off: `403 External alert sources not enabled`. The provider says `Incidents are disabled on this server`. On refresh it only warns and keeps the last state, so a later destroy still works once the flag is back on |
| `oncall_team` on `openobserve_alert` | Enterprise with on-call; the attribute itself exists from server v1.1.0 | An older server drops it silently; the provider reports the setting and the version it needs |

The on-call routes are only mounted on an Enterprise build with
`O2_ONCALL_ENABLED` on, so open source, a release before v1.2.0 and a server
with the flag off all answer the same bare 404. (A `403 Not Supported`, which
the handlers keep for a non-Enterprise build, gets the same diagnostic.) The
answer for an organization that does not exist, `Organization not found`,
looks the same, so the team, member, channel, ownership, routing and policy
diagnostics also say to check `org_id`. The schedule's does not.

Permissions: on-call configuration is the `oncall` resource in RBAC;
integrations are `incident_integrations`. On-call answers a missing grant with
a plain 403, and the provider says which grant. For integrations, the one 403
that is not about grants is `External alert sources not enabled` (the flag).

## The pieces

| Resource | Cardinality | Create | Destroy |
|---|---|---|---|
| `openobserve_oncall_team` | per team | Creates the team **and its escalation policy** | Deletes the team, its members, schedule, policy, overrides and ownership rules. Refused while it is the default team or an alert names it |
| `openobserve_oncall_team_member` | per person | Adds one person; adding twice is a server no-op | Removes them, takes them off every rotation, drops their future overrides |
| `openobserve_oncall_schedule` | **singleton per team** | Replaces whatever schedule the team has | Saves an **empty** schedule (no rotations). The row stays until the team goes |
| `openobserve_oncall_escalation_policy` | **singleton per team** | Adopts the policy the server made and overwrites it | **Resets** to the server's whole-team ladder; deletes nothing |
| `openobserve_oncall_team_channel` | **singleton per team** | Overwrites the team's channel | Puts the team back on its policy's `destinations` and unticks the same-room destination |
| `openobserve_oncall_ownership_rule` | per rule | Claims a dimension path | Deletes the rule |
| `openobserve_oncall_routing_config` | **singleton per org** | Overwrites the default team | **Clears** the default; unrouted signals go to the unrouted queue |
| `openobserve_incident_integration` | per integration | Creates it; the server generates `token` and `url` | Deletes it |

Declare at most one schedule, policy and channel per team, and one routing
config per organization. Two resources on one singleton fight on every apply.

Destroying a singleton never restores what was there before Terraform took it
over. The routing config in particular is org-wide: applying it in an org that
already has a default team replaces that team, and destroying it leaves the
org with none.

## Ordering rules

Each of these is a server refusal when violated. Expressing them as references
rather than literals is what makes Terraform order creates and destroys
correctly.

1. **Users before members.** A member must be a user of the organization (the
   root user is always accepted). Otherwise:
   `` `x` is not a user of this organization; add them to the org before putting them on call ``.
   Reference `openobserve_user.x.email` from `user_email`.

2. **Members before shifts.** Every `shift_rule.members` entry must already be
   on the team: `only members of this team can be on its rotations, and these
   people are not: ...; add them to the team first`. Build `members` from the
   member resources, not from literal emails:

   ```hcl
   locals {
     m = { for k, v in openobserve_oncall_team_member.payments : k => v.user_email }
   }
   # members = [local.m.alice, local.m.bob]
   ```

   The same reference makes Terraform take someone off the shift before it
   removes them from the team.

3. **Members before the policy names them.** A `user_emails` entry must be on
   the team. The server collects every problem into one message:
   `this escalation policy would page nobody at some of its levels: ...`.

4. **Policy references schedule rotation ids.** Write
   `openobserve_oncall_schedule.x.rotation[0].id`, never `"primary"`. The
   server refuses a schedule that drops a rotation a hand-edited policy still
   pages, and the reference makes Terraform write the policy after the
   schedule and destroy it before the schedule.

5. **Removing a rotation the policy pages takes two applies.** Because the
   policy depends on the schedule, Terraform updates the schedule first, and
   the server refuses it:

   ```
   this team's escalation policy pages Secondary, and the schedule being saved
   has no such rotation, so those rungs would page nobody; keep the rotation, or
   edit the policy first
   ```

   Take the rotation out of the policy and apply, then out of the schedule and
   apply. Verified live. Renaming a rotation's `id` is the same operation.

6. **Alerts and the routing config before the team.** The server refuses to
   delete a team (409) while it is the org's default:
   `` `x` is this organization's default on-call team, so deleting it would
   leave everything that does not route with nowhere to go; nominate a
   different default team first, or clear the setting ``, or while alerts
   name it: `x is the on-call team of 2 alerts (a, b); point them at another team
   first`. Reference `openobserve_oncall_team.x.id` from both, and Terraform
   removes them first when they are destroyed with the team. An alert you keep
   is different: deleting its `oncall_team` line does **not** clear the field
   (unset keeps the server's value), so the delete is still refused. Set
   `oncall_team = ""`, or another team's id, in the same apply. Nothing else blocks a team delete: ownership rules,
   overrides, the schedule and the policy go with it, and incident
   integrations do not reference teams.

7. **Replacing a team is destroy-then-create**, so it fails the same way while
   the team is the default or named by alerts. Repoint those first.

8. **Destinations before the policy and channel.** A policy `destinations`
   entry that does not exist is refused
   (``there is no destination named `x` ``), as is a Slack app destination
   (`Slack app destinations cannot receive on-call pages; use the team
   channel`) or a Jira one (`Jira destinations only accept alert, composite
   alert and incident notifications`). The team
   channel refuses Slack app and Jira destinations too, but does **not** check
   that a name exists, so a typo saves and posts nowhere. Reference
   `openobserve_alert_destination.x.name` in both.

## Teams

- `name`: unique per org, 1 to 200 characters, no leading or trailing spaces
  (the server trims, so the provider refuses them at plan). A duplicate is
  409 `` a team named `x` already exists ``, on create and on rename.
- `timezone`: IANA name, defaults to `UTC`. An unknown one is
  `` `x` is not a known IANA timezone ``; the provider leaves this check to the
  server. Changing it also moves a schedule that was in the old zone.
- `description`: removing it clears it on the server.
- The `id` is a KSUID. It is what every `team_id`, `default_team_id` and
  `openobserve_alert.oncall_team` takes.

## Members

One resource per person, usually `for_each`. People added outside Terraform
are left alone.

The server stores emails lowercased (ASCII only). The provider matches
case-insensitively, keeps the configured spelling, and does **not** replace
the membership when only the case changes. The resource `id` is
`{team_id}/{lowercased email}`.

Membership changes the schedule on the server; see [Drift](#drift-sources).

## Schedules

```hcl
resource "openobserve_oncall_schedule" "payments" {
  team_id = openobserve_oncall_team.payments.id

  rotation {
    id   = "primary"          # yours to choose; the policy names it
    name = "Primary"          # shown on pages, max 64 characters

    shift_rule {
      members      = [local.m.alice, local.m.bob]   # handover order
      shift_length = "168h"
      anchor       = "2026-01-05T09:00:00+01:00"    # members[0]'s shift starts here
    }

    shift_rule {
      members      = [local.m.carol]
      shift_length = "24h"
      anchor       = "2026-01-05T09:00:00+01:00"
      priority     = 10                              # wins while both apply
      restriction {
        days       = ["mon", "tue", "wed", "thu", "fri"]
        start_time = "09:00"
        end_time   = "17:00"
      }
    }
  }
}
```

A rotation resolves to exactly one person at any instant. Two people on call
at once is two rotations. Rotation order matters only to the server's
generated policy, which pages the first as primary and the second as
secondary.

### Units

The server stores everything in microseconds. The provider takes:

| Attribute | Format | Notes |
|---|---|---|
| `shift_length` | Go duration: `168h`, `24h`, `12h30m` | **Days are not a unit**: `7d` is refused at plan. Must be positive and a whole number of microseconds. Counted on the local wall clock, so a shift across a DST change is an hour shorter or longer. Read back in the largest whole unit (`168h`, `90m`); a configured spelling of the same length is kept |
| `anchor`, `starts_at`, `ends_at` | RFC 3339 | Any spelling of the same instant is kept. An **imported** schedule reads anchors in UTC, so an offset spelling plans one no-op update after import |
| `restriction.start_time` | `HH:MM`, `00:00` to `23:59` | Inclusive |
| `restriction.end_time` | `HH:MM`, `00:00` to `24:00` | Exclusive. Earlier than `start_time` wraps midnight; equal is refused |
| `restriction.days` | `mon` to `sun` | Unset is every day; `[]` is refused at plan. A window that wraps midnight belongs to the day it starts on |
| `priority` | integer, default 0 | Higher wins |

### Timezone

Leave `timezone` unset to follow the team. The provider then leaves it out of
the PUT and the server applies the team's, which is why the plan shows it as
`(known after apply)` whenever anything else in the schedule changes. A
timezone set here that differs from the team's stays put when the team's
changes; one equal to the team's **old** zone is moved by the server too,
which plans a diff the next apply undoes.

### Refused at plan

- Rotation `id`s unique within the schedule, **ignoring case**. Server text:
  `` two rotations share the id `x`, so a level naming it would be ambiguous ``.
- A `shift_rule` needs at least one member, each listed once ignoring case.
- `ends_at` after `starts_at`.
- A restriction whose start equals its end covers nothing and is refused.
- Two rules of one rotation **tie** when they have the same `priority` and the
  same restrictions, **even if `starts_at`/`ends_at` keep them apart**, or the
  same priority, the same number of restrictions, the same `anchor`, and
  windows that can overlap. Server text: `` in rotation `x`, the shift rules `a`
  and `b` can apply at the same time and neither outranks the other; give one a
  higher priority ``. To retire a rule with `ends_at` and add its successor, give
  the successor a different priority.

### Other refusals at apply

- A shift member not on the team (rule 2 above).
- Dropping a rotation a hand-edited policy pages (rule 5).
- Dropping a rotation somebody is covering, now or later:
  `` `x` is covering `primary` (cover `id`), and the schedule being saved has no
  such rotation ... keep the rotation, or delete the cover first ``. Overrides
  are not managed by Terraform; delete the cover in the UI first.
- Destroying the schedule hits the same two checks, because destroy saves an
  empty schedule. The provider's message says so and offers
  `terraform state rm` to stop managing the schedule without changing it.

`openobserve_oncall_schedule_presets` lists the shapes the UI offers (follow
the sun, weekdays and weekend, split week, business hours plus nights) with
their layers and inputs (`jsondecode(inputs)`). A preset is a starting point
that writes ordinary shift rules; nothing about it is stored, and there is
nothing to reference.

## Escalation policies

```hcl
resource "openobserve_oncall_escalation_policy" "payments" {
  team_id      = openobserve_oncall_team.payments.id
  destinations = [openobserve_alert_destination.room.name]   # for the webhook channel

  rung {
    priority = 1
    channels = ["email", "sms", "webhook"]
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

The configuration owns the whole policy: rungs not configured are removed,
`destinations` defaults to none, `l0` defaults to the server's defaults. A
priority without a rung pages nobody; no rungs at all means the team is never
paged.

### Rungs and steps

| Rule | Where it is caught |
|---|---|
| At most 5 rungs, `priority` 1 (P1, most urgent) to 5 | Plan |
| Rungs in **ascending** priority, one per priority | Plan. Read returns them sorted, so any other order would diff after an import |
| Steps in **ascending** `after_seconds`, no two with the same delay | Plan. Steps that fire together are one step with both targets |
| Every step pages someone: `rotation_ids`, `everyone_in_rotation_ids`, `user_emails` or `whole_team = true` | Plan. Remove the step to page nobody at that time |
| A rung with a step needs `channels` | Plan |
| `sms`, `voice` or `slack` need `email` too | Plan. Server text: `` priority `P1` pages by SMS, voice or Slack, so it must also page by email `` |
| `user_emails` must be team members; `destinations` must exist and be pageable | Apply (rules 3 and 8) |
| Rotation ids are **not** checked on save | Nowhere. A mistyped id pages nobody, and then every schedule change is refused because the policy names a rotation the schedule lacks |

`after_seconds` is seconds from when the page opened (the server stores
microseconds; a sub-second delay set elsewhere reads back rounded down).

Targets: `rotation_ids` pages whoever is on call in each; `everyone_in_rotation_ids`
pages everyone in it, on shift or not, except people marked away who are not
covering; `user_emails` pages named members (skipped while away); `whole_team`
pages every member.

Channels: `email`, `sms`, `voice`, `slack` (a DM to the person's linked Slack
account) and `webhook` (a post to the policy's `destinations`). A channel set
on the team itself takes precedence over `destinations`.

A `409` on a policy that pages on `slack` means the cluster's nodes run
different versions; retry once every node is upgraded.

### `l0`

How the AI SRE agent relates to paging. Every field defaults to the server's
default, so omitting `l0`, or any field of it, sets that default rather than
leaving the server's value.

| Field | Values | Default |
|---|---|---|
| `mode.p1` | `parallel`, `off`. A P1 page is never held | `parallel` |
| `mode.p2`, `mode.p3` | `parallel`, `gate`, `off` | `gate` |
| `mode.p4` (covers P4 and P5) | `only`, `off` | `only` |
| `triage_budget_seconds` | 30 to 600; how long a gated page is held | 90 |
| `allow_promotion` / `max_promotion_steps` | bool / 0 to 255 | `true` / 2 |
| `allow_downgrade` | bool | `true` |
| `allow_suppress` | bool; a high-confidence verdict may silence the page | `false` |

The server refuses a gated P1, a gated P4, and a budget outside 30 to 600
rather than clamping. All three are caught at plan.

### What destroy writes

P1 whole team at 0, 5 and 15 minutes; P2 at 0 and 15; P3 at 0 and 30; all by
email; P4 and P5 page nobody; no destinations; default `l0`. This is also
what a team without rotations starts with. The server treats it as its own
ladder, so the next schedule or membership change replaces it with the
rotation-based default. When the team is already gone, destroy just drops
state.

## Team channel

The alert destinations a page's record is posted to (the room), as opposed to
the people the ladder wakes. A team that never set one falls back to its
policy's `destinations`.

- `destinations = []` means deliberately no channel.
- `slack_same_room_destination` must also be in `destinations`; checked at plan.
- The team's native Slack room (`/o2 oncall here` in Slack) is not managed
  here and is left alone.
- A channel reset to the policy outside Terraform is removed from state and
  planned for creation again.
- Import only works for a team with a channel of its own; for one still on
  its policy, create the resource instead.

## Routing: how a page finds a team

Precedence, highest first:

1. `oncall_team` on the alert.
2. The ownership rule whose dimensions match the alert most specifically.
3. The org's default team (`openobserve_oncall_routing_config`).
4. Otherwise the signal is unrouted and pages nobody.

### `oncall_team` on `openobserve_alert`

```hcl
oncall_team = openobserve_oncall_team.payments.id
```

The server refuses an id that is not a team of this organization:
`` oncall_team `x` is not an on-call team in this organization `` (400).
Left unset, the provider keeps whatever the server holds across updates, so a
team set in the UI survives an unrelated change. That also means **removing
the line does not clear it**: set it to `""` to clear it and go back to
ownership discovery. A team that an alert still names cannot be deleted.

### Ownership rules

```hcl
resource "openobserve_oncall_ownership_rule" "checkout" {
  team_id    = openobserve_oncall_team.payments.id
  dimensions = { service = "checkout", "k8s-cluster" = "prod-*" }
}
```

`service` is the only dimension name every org accepts. `k8s-cluster` above
works only where the org has that correlation field group.

- Every dimension must match. At least one is required: an empty rule would
  own every alert.
- Names are the org's correlation field group ids. `service` is always
  accepted; anything else not a field group is refused at apply with
  `` `x` is not a correlation field group in this org (field groups are ids
  like ...) ``.
- Values must be **lowercase** (the server lowercases them), not blank, and
  without leading or trailing spaces. All caught at plan.
- `*` only as the last character, as a prefix claim (`db-*`). A bare `*` is
  refused: nominate a default team instead.
- **A path can be claimed by only one rule in the org**, whichever team owns
  it. Paths compare after trimming names and lowercasing values, ignoring
  order. 409 `x already owns this path` (another team) or `This team already
  owns this path` (same team). Wildcards are compared as written, so
  `pay-*` and `pay` can be claimed by different rules.
- Changing `team_id` or `dimensions` updates in place. If the old team is
  replaced in the same apply (deleting it deleted the rule), the update
  creates the rule anew under a new id.

### Default team

```hcl
resource "openobserve_oncall_routing_config" "this" {
  default_team_id = openobserve_oncall_team.payments.id
}
```

A team of another organization is refused as not found. Cleared outside
Terraform, the resource is dropped from state and planned for creation again.

## Incident integrations

An inbound endpoint that Grafana, Alertmanager or any webhook sender posts
alerts to; they open or join incidents. Needs `O2_INCIDENTS_ENABLED=true`.

| Attribute | Behaviour |
|---|---|
| `name` | Unique per org, at most 100 bytes, not blank, not `default` (all but uniqueness at plan). A taken name on create is a 400; a rename onto a taken name is caught by the provider before the PATCH, because the server would answer a raw 500 unique-constraint error |
| `source_type` | `auto` (default), `grafana`, `alertmanager`, `generic`. **Changing it replaces** the integration, which issues a new token |
| `config` | JSON object, default `{}`. **Changing it replaces.** A `destinations` key inside it is refused at plan: use the attribute |
| `destinations` | Alert destination names. Empty uses the org's default incident destinations |
| `enabled` | Default `true`. Its own endpoint; the provider handles it |
| `token`, `url` | Generated, sensitive. `url` is a path relative to the base URL, `/api/v2/{org}/incidents/events/{token}` |
| `token_rotation_trigger` | Change it **from one value to another** to rotate. Setting it where it had none (create, after import, first added) only records it; removing it does not rotate. The old token stops working at once |

Every org has a built-in `default` integration that cannot be deleted,
managed or imported. An integration that keeps destinations in the legacy
`config.destinations` cannot be imported either: recreate it.

There is no single-object read; the provider finds the integration in the
list. A PATCH to a deleted id succeeds without doing anything, so the provider
checks first and reports it as deleted outside Terraform.

## Drift sources

The server changes on-call state on its own in three ways. All three show as
a diff that the next apply undoes; none is a provider bug.

**Membership re-slots people into rotations.** Adding a member:
- to a team with no rotations generates a weekly `Primary` rotation (and from
  two members a `Secondary`);
- to a team whose rotations each have a single unrestricted, priority-0 rule,
  when the person is on no rotation, appends them to every rotation and
  re-anchors it;
- to a team with several or restricted rules, does nothing.

Removing a member takes them off every rule, re-anchors those rules, and drops
rules and rotations left with nobody. That last write goes straight to the
schedule with no check against the policy, so removing someone **outside
Terraform** can drop a rotation a hand-edited policy still pages. The policy
then names a rotation that no longer exists, and every later schedule write is
refused with the "escalation policy pages X" message until the policy stops
naming it. **Put every team member on a rotation in the schedule resource**,
build `members` from the member resources, and change membership through
Terraform, and the two stay in step. The example does this and plans clean.

**The server rewrites a ladder it considers its own.** When the team's
rotations change (a schedule write, or a member added or removed), a policy
that is exactly the whole-team ladder above, or has the same steps as the
server's rotation-based default (whatever its channels), is regenerated for
the new rotations. A policy written that way in Terraform can therefore drift.
Any other ladder is left alone, and the server refuses schedule changes that
would orphan it instead.

**The team's timezone moves the schedule** when the schedule was in the old
zone (see [Timezone](#timezone)).

Other things that look like drift but are not:

- A schedule `anchor` with an offset after import (UTC on read). One update,
  no change on the server.
- A member's email case after import with a different spelling. One in-place
  update, never a replace.
- `token_rotation_trigger` after importing an integration. One update that
  only records the value.

## Import

| Resource | ID |
|---|---|
| `openobserve_oncall_team` | `{org}/{team_id}` or `{team_id}` |
| `openobserve_oncall_team_member` | `{org}/{team_id}/{email}` or `{team_id}/{email}`; email in any case |
| `openobserve_oncall_schedule` | `{org}/{team_id}` or `{team_id}`. Fails for a team with no schedule yet: create it instead |
| `openobserve_oncall_escalation_policy` | `{org}/{team_id}` or `{team_id}` |
| `openobserve_oncall_team_channel` | `{org}/{team_id}` or `{team_id}`. Fails while the team uses its policy's destinations |
| `openobserve_oncall_ownership_rule` | `{org}/{rule_id}` or `{rule_id}` |
| `openobserve_oncall_routing_config` | `{org}`. Fails when no default team is set |
| `openobserve_incident_integration` | `{org}/{integration_id}` or `{integration_id}`. Not `default` |

Team ids come from `data "openobserve_oncall_teams"` (`teams[*].id`) or
`data "openobserve_oncall_team" { name = "Payments" }`; that data source takes
exactly one of `id` or `name`, and `name` matches exactly. Rule ids come from
`GET /api/{org}/oncall/ownership`, integration ids from
`GET /api/v2/{org}/incidents/integrations`.

Verified live: after importing all eight, the first plan showed exactly the
three expected updates (schedule anchors in UTC, a member email spelled in
upper case, the integration's rotation trigger), one apply converged, and the
next plan was clean.

## Data sources

| Data source | Gives |
|---|---|
| `openobserve_oncall_team` | One team by `id` or `name`: `timezone`, `description`, `channel_destinations` (null while on the policy's) |
| `openobserve_oncall_teams` | Every team, ordered by id (roughly creation order) |
| `openobserve_oncall_schedule_presets` | The built-in schedule shapes; compiled into the server |

## Example

`examples/oncall/main.tf` is a complete team: three users, the team, members,
a two-rotation schedule with a restricted business-hours rule, a policy that
pages through both rotations, a channel, an ownership rule, the org default,
an alert with `oncall_team`, and a Grafana integration. It passed the
five-step check against Enterprise v1.2.0.
