# Import, adoption and drift

## 1. Every resource supports import

```bash
terraform import openobserve_organization.example      my-org
terraform import openobserve_stream.example            default/logs/app_logs
terraform import openobserve_folder.example            default/dashboards/7123abc
terraform import openobserve_dashboard.example         default/7123abc
terraform import openobserve_user.example              default/user@example.com
terraform import openobserve_service_account.example   default/ci@example.com
terraform import openobserve_role.example              default/analyst
terraform import openobserve_group.example             default/sre
terraform import openobserve_alert_template.example    default/slack
terraform import openobserve_alert_destination.example default/pagerduty
terraform import openobserve_alert.example             default/2fXkZ8QlmNbYcV1pR3sT
terraform import openobserve_alert.example             default/my_folder_id/2fXkZ8QlmNbYcV1pR3sT
terraform import openobserve_anomaly_alert.example     default/3LhlQwAIzEk7kGxqLOHIBgNiQtx
terraform import openobserve_downtime.example          default/3LidhdqdOAv068f3A3B8XUOAX9w
terraform import openobserve_downtime.example          3LidhdqdOAv068f3A3B8XUOAX9w
terraform import openobserve_composite_alert.example   default/2fXkZ8QlmNbYcV1pR3sT
terraform import openobserve_slo.example               default/2fXkZ8QlmNbYcV1pR3sT
terraform import openobserve_function.example          default/redact_email
terraform import openobserve_pipeline_destination.example default/warehouse
terraform import openobserve_pipeline.example          default/7497861055431835648
terraform import openobserve_oncall_team.example               default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import 'openobserve_oncall_team_member.example["a"]' default/3MpcrdSzvKviUkIk0KX0Upoo7i4/alice@example.com
terraform import openobserve_oncall_schedule.example           default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_escalation_policy.example  default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_team_channel.example       default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_ownership_rule.example     default/3Mpcrei14n7jrFTTf3ELANd3zEs
terraform import openobserve_oncall_routing_config.example     default
terraform import openobserve_incident_integration.example      default/3Mpd5JHco6brmK3yxNOlRM52l9e
terraform import openobserve_status_page.example        default/7533184452961239040
terraform import openobserve_status_page_domain.example default/7533184452961239040/7533184453254840320
terraform import openobserve_report.example             default/3Mpd1xW9rPHm0RuCIQQiukmZH6y
terraform import openobserve_saved_view.example         default/3Mpd1xglV84doULvJ4rlY1Ic8ua
terraform import openobserve_regex_pattern.example      default/7533183168287866880
terraform import openobserve_stream_pattern_association.example default/logs/app/message/7533183168287866880
terraform import openobserve_cipher_key.example         default/app_key
terraform import openobserve_fleet.example              default/7533184784491610112
terraform import openobserve_fleet_config.example       default/otlp-gateway
terraform import openobserve_fleet_token.example        default/3MpdCIxaLtg0IChRs5HDXzp2fGe
terraform import openobserve_fleet_settings.example     default
terraform import openobserve_org_settings.example       default
terraform import openobserve_alert_calibration_config.example default
terraform import openobserve_password_policy.example    _meta
```

Two ID shapes are in play. Alerts, composites, SLOs, anomaly alerts,
downtimes, reports, and on-call teams, ownership rules and incident
integrations use **KSUIDs** (`2fXkZ8QlmNbYcV1pR3sT`). Folders, dashboards and
pipelines use **snowflake-style integers as strings** (`7494175832848465920`).

Functions and pipeline destinations are addressed by name rather than by an
identifier, so their import IDs are `{org_id}/{name}`. So are cipher keys and
fleet configurations (`config_id` is the name). A cipher key name containing
`/` needs the org prefix, since the first `/` separates the org.

An alert also imports as `{org_id}/{folder_id}/{alert_id}` (provider 1.5.0+);
the folder is only where the lookup starts, and the folder the server reports
wins.

On-call is addressed by **team**. The schedule, escalation policy and channel
are singletons of a team, so all three import by the team's id, and a member
by `{team_id}/{email}` (any case; the server stores it lowercased). Three
on-call imports can fail on a healthy server: a schedule for a team that has
none yet, a team channel while the team still uses its policy's destinations,
and the routing config while no default team is set. In each case create the
resource instead. The built-in `default` incident integration, and one that
keeps its destinations in `config.destinations`, cannot be imported.

A stream pattern association has no ID of its own: it imports as
`{org_id}/{stream_type}/{stream_name}/{field}/{pattern_id}`.

The singletons (`openobserve_oncall_routing_config`, `openobserve_org_settings`,
`openobserve_fleet_settings`, `openobserve_alert_calibration_config`) import by
organization alone, and `openobserve_password_policy` only as `_meta`; any
other ID is refused. Downtimes, every on-call resource but the routing config,
and every status page, report, saved view, data protection and fleet resource
other than the singletons also accept the ID without the leading `{org_id}/`,
meaning the provider's organization.

## 2. Finding identifiers

The data sources are the fastest way:

```hcl
data "openobserve_alerts" "all" {}
data "openobserve_slos" "all" {}
data "openobserve_dashboards" "all" {}
data "openobserve_folders" "alerts" { folder_type = "alerts" }
data "openobserve_pipelines" "all" {}

output "alert_ids" {
  value = { for a in data.openobserve_alerts.all.alerts : a.name => a.alert_id }
}

output "composite_ids" {
  value = {
    for a in data.openobserve_alerts.all.alerts :
    a.name => a.alert_id if a.alert_type == "composite"
  }
}

output "slo_ids" {
  value = { for s in data.openobserve_slos.all.slos : s.name => s.slo_id }
}

# A pipeline's identifier appears nowhere in configuration, so this is the only
# way to find what an import needs.
output "pipeline_ids" {
  value = { for p in data.openobserve_pipelines.all.pipelines : p.name => p.pipeline_id }
}

data "openobserve_oncall_teams" "all" {}

output "oncall_team_ids" {
  value = { for t in data.openobserve_oncall_teams.all.teams : t.name => t.id }
}
```

Several resources have no data source. Take the ID from the object's URL in the
UI, or from the API:

| Resource | Where to find the ID |
|---|---|
| Anomaly alert | `GET /api/{org}/anomaly_detection` |
| Downtime | `GET /api/v2/{org}/downtimes` |
| On-call ownership rule | `GET /api/{org}/oncall/ownership` |
| Incident integration | `GET /api/v2/{org}/incidents/integrations` |
| Status page | `GET /api/{org}/status_pages` |
| Status page domain | `GET /api/{org}/status_pages/{status_page_id}/domains` |
| Report | `GET /api/v2/{org}/reports` |
| Saved view | `GET /api/{org}/savedviews` |
| Regex pattern | `GET /api/{org}/re_patterns` |
| Fleet | `GET /api/{org}/fleet/fleets` |
| Enrollment token | `GET /api/{org}/fleet/tokens` |

## 3. Expect a diff on the first plan after import

Import populates state from the server with no configuration to compare against,
so the first plan reconciles what you wrote against what the server stored.
**When the configuration describes the imported object, applying converges in
place and recreates nothing.** This was verified for every resource type:
import, apply once, then a clean plan. The exceptions are listed below: a first
apply that re-sends a secret, reschedules a report, resets unset settings, or
replaces a resource whose configuration differs in a replacing attribute.

The clearest example of a reconciling diff is a composite alert's `expression`.
The server stores a fully parenthesized rewrite, and after import there is no
configured spelling to preserve, so the first plan shows the canonical form
changing to yours.

Some imports need no reconciling apply at all: a downtime (the configured
`condition` is compared by meaning, and timestamps by instant) and an alert
whose configuration matches the server. Both were verified as import then a
clean plan.

On-call has three expected first-plan diffs after import, all in-place. A
schedule reads its `anchor`s back in UTC, so a configuration written with an
offset updates once. A member imported under an email whose case differs from
the configuration's updates once, and is never replaced. An incident
integration's `token_rotation_trigger` is only recorded by the first apply
after import; changing it after that rotates the token. Verified live across
all eight on-call resources: those three updates, one apply, then a clean plan.

**Secrets that cannot be imported are sent again.** The first apply after an
import sends the configured value. Verified against Enterprise v1.2.0 for
`openobserve_cipher_key`: one in-place update of `store.local`, then a clean
plan.

| Resource | Not imported | First plan after import |
|---|---|---|
| `openobserve_cipher_key` | `store.local`, Akeyless `access_id`, `access_key`, LDAP credentials | In-place update adding them |
| `openobserve_status_page` | `password` (only a hash is stored); the import warns `Status page password not imported` | In-place update setting it |
| `openobserve_status_page_domain` | `txt_value` once the domain is verified | None; it stays null |
| `openobserve_fleet_token` | `token`, unless the provider's user may change the token's fleet | None; it stays null |

**Some resources change, or are replaced, unless the configuration is written
to match what the server stores:**

- **`openobserve_report`**: `start` is read back in UTC. The same instant
  written with an offset plans an update, and **every update reschedules the
  report**, sending it at once when `start` is in the past. Dashboards are read
  in the server's order; write the `dashboard` blocks in that order.
- **`openobserve_fleet_config`**: set `description` to the server's value before
  planning. A different one **replaces** the configuration, which deletes its
  published versions (and fails while a fleet uses it). `message` is read from
  the latest version.
- **`openobserve_regex_pattern`**: a different `name` or `description`
  **replaces** the pattern.
- **`openobserve_saved_view`**: copy `data` from state rather than writing it;
  its layout is the UI's.
- **`openobserve_password_policy`** and **`openobserve_alert_calibration_config`**:
  every attribute left out of the configuration is set to the server default, so
  after importing, write every value you want to keep.
- **`openobserve_org_settings`**: the opposite. Only configured attributes are
  managed, so an import plans nothing for the ones you leave out.

If a plan after import wants to **replace** rather than update, something is
genuinely different: usually `org_id`, `stream_type` or `stream_name`, all of
which are `RequiresReplace`, or one of the replacing attributes listed above.

## 4. Adopting rather than recreating

Several resources adopt an existing object instead of failing:

| Resource | Adoption behaviour |
|---|---|
| `openobserve_stream` | `400 "stream already exists"` treated as success |
| `openobserve_user` | `409 "User is already part of the organization"` treated as success |
| `openobserve_function` | `400 "Function already exist"` falls through to the update endpoint |
| `openobserve_oncall_schedule` | A team has one schedule. Create replaces it, including the `Primary` and `Secondary` rotations the server generates when members join |
| `openobserve_oncall_escalation_policy` | The server creates the policy with the team. Create overwrites it; destroy resets it to the whole-team ladder |
| `openobserve_oncall_team_channel` | Create overwrites the team's channel; destroy returns the team to its policy's destinations |
| `openobserve_oncall_routing_config` | Org-wide. Create overwrites any default team; destroy clears it rather than restoring the previous one |
| `openobserve_org_settings` | Adopts the organization's settings; writes only configured attributes |
| `openobserve_password_policy` | Adopts the instance policy and **overwrites all of it** |
| `openobserve_alert_calibration_config` | Adopts the org's config and overwrites it |
| `openobserve_fleet_settings` | Adopts the org's fleet settings and overwrites them |
| `openobserve_stream_pattern_association` | **Does not adopt**: an existing association fails with `Pattern association already exists` and the import ID |

`openobserve_org_settings`, `openobserve_password_policy`,
`openobserve_alert_calibration_config` and `openobserve_fleet_settings` cannot
be deleted. Destroy drops them from state and leaves the server as it is,
except the last three with `reset_on_destroy = true`, which write the server
defaults. `reset_on_destroy` is read from state, so apply a change to it before
destroying.

**Settings the configuration leaves unset are kept, not reset.**
`openobserve_alert` reads the server just before each update and sends back
what it holds for `notify_on_recovery`, `recovery_destinations`,
`keep_firing_for`, `suppress_repeats`, `runbook_url`, `oncall_team`,
`destinations`, `trigger_condition.operator`, `trigger_condition.threshold`,
`aggregation.group_by` and `query_condition.promql_rule_mode` (kept when unset
since provider 1.5.0; the recovery, runbook, on-call and rule-mode settings
other than `notify_on_recovery` became settable in 1.6.0), and for
`warning_destinations` (added in provider 1.10.0). So a value set in
the UI survives an unrelated change and never shows as drift while unset. Set
the attribute to take ownership; a change made elsewhere then shows in the
plan. Removing it from the configuration releases it without changing the
server. `runbook_url = ""` and `oncall_team = ""` are how to clear those two.
Destination `metadata` works the same way, and `{}` clears it.

`openobserve_anomaly_alert` does the opposite for its nullable settings
(`band_width`, `alert_budget_per_day`, `alert_window_recover_pct`, `priority`,
`detection_function_field`): removing one sends `null` and clears it.

To move an existing resource onto a new schema without touching the server:

```bash
terraform state rm openobserve_stream.app_logs
terraform import openobserve_stream.app_logs default/logs/app_logs
```

## 5. How the provider decides what counts as drift

Several reconciliation strategies, each solving a real problem. Knowing which one
applies explains most "why is this not showing a diff" questions.

**JSON subset (dashboards).** The server enriches a stored dashboard with
`dashboardId`, `created` and others. If the server's document still contains
everything the configured document asked for, the configured value stays in
state. Change a value the server disagrees with and the difference surfaces
normally.

**Set superset (stream lists).** OpenObserve derives some list settings from
others, so the server's `index_fields` can be a strict superset of what was
configured. A superset is not drift; anything else is.

**Spelling preservation (role permissions, composite expressions, VRL bodies).**
`stream` and `stream:_all_myorg` name the same grant; `{a} && {b}` and
`({a} && {b})` are the same expression; a VRL body with and without the trailing
`.` the server appends is the same program. The server only reports one form.
Whichever spelling was configured is kept when the two describe the same thing.

A pipeline's condition node uses the JSON subset rule instead, because
`jsonencode()` sorts keys alphabetically while the server returns them in struct
order.

**JSON equality (saved views).** The server's formatting and key order in
`openobserve_saved_view.data` are not drift.

**Name matching (status page components).** Planned components are paired with
existing ones by `name`, so a reorder keeps each component's `id` and its
uptime history. Renaming a component makes a new component.

**Case-insensitive email matching.** `openobserve_user`,
`openobserve_service_account` and the `users` of roles and groups (1.7.0+), and
`openobserve_oncall_team_member` (1.8.0), keep the configured spelling when the
server holds the same email in lowercase. On a user or service account `email`
is still `RequiresReplace`, so editing only its case plans a replacement; an
on-call team member does not.

**Read-back with retry.** `openobserve_stream` (1.4.2+), `openobserve_user`
(1.7.1+, up to 15 seconds), `openobserve_org_settings`, and
`openobserve_stream_pattern_association` (up to 30 seconds on a cluster) re-read
after a write until the server's caches show the planned values, rather than
recording a stale read.

**Unset keeps the server's value.** Folder `icon` (1.7.0+) and
`openobserve_status_page.confirm_after_secs` (which the server cannot unset)
keep whatever the server has while they are not configured, as do the alert
settings listed in section 4.

**Not read back at all**, so changes made outside Terraform are invisible:
cipher key secrets, the status page password (except whether one is set), and a
user's `custom_roles`.

**Folder resolution (alerts).** With RBAC and `list_only_permitted`, the
org-wide alert list hides alerts the user only reaches through folder grants.
The provider checks the folder in state, then lists each alert folder once per
run (provider 1.5.0+). If none of them holds the alert, `folder_id` keeps its
last value and a warning, `Alert folder not found`, says so. After upgrading
to 1.5.0, an alert moved in the UI while its configuration left `folder_id`
unset plans one move back to `default`: that is real drift that was invisible
before. Set `folder_id` to keep it where it is.

**Training state (anomaly alerts).** `band_k`, `band_grouping`, the training
span, `is_trained` and `status` change in the background as training runs.
The band and the span are null right after the first apply (`is_trained` is
false until training finishes), and an update keeps all of them at their
planned values even if training finished in between; the next refresh picks
them up. A change in them is never resource drift.

**Finished downtimes.** A downtime that was `ended`, `cancelled` or
`ended_early` when last read stays in state after the server's retention
deletes it, so a cancelled window is not recreated. Replace it to schedule it
again.

### Optional booleans

Terraform requires the value applied to an Optional attribute to match
configuration exactly, so writing `false` where the user wrote nothing is an
inconsistent-result error. The provider leaves a server `false` as null when the
attribute was unset, and reports anything else.

This is why `ignore_case`, `multi_alert` and similar optional flags do not
appear in state when you did not set them.

## 6. Server-managed fields

Do not set these; they are computed and setting them either errors or is
ignored:

`id`, `alert_id`, `slo_id`, `folder_id` (when computed), `owner`,
`last_triggered_at`, `last_satisfied_at`, `updated_at`, `last_edited_by`,
`definition_generation`, `scheduler_job_present`, `child_alert_ids`,
`is_default` on templates, `token` on service accounts, `effective_name` on
streams, `num_args` on functions, and `pipeline_id`, `version` and every node's
`io_type` and position on pipelines; `status` on downtimes, and
`duration_secs` on a one-time downtime's `schedule` (the server sets it to the
span); and `anomaly_id`, `band_grouping`, `band_k`, `training_data_start_us`,
`training_data_end_us`, `is_trained` and `status` on anomaly alerts.

## 7. A plan that will not settle

Work through these in order.

1. **Two resources own one fact.** The most common cause. `openobserve_role.users`
   and `openobserve_user.custom_roles` write the same grant; using both means
   each removes what the other adds. Pick one direction. The same goes for a
   singleton declared twice: `openobserve_org_settings`,
   `openobserve_fleet_settings`, `openobserve_alert_calibration_config` (each
   per organization) and `openobserve_password_policy` (per instance) each
   describe one server object, and two declarations overwrite each other on
   every apply.

2. **A `RequiresReplace` attribute changed.** `org_id`, `stream_type`,
   `stream_name` on alerts; `description` on fleet configurations; `name` and
   `description` on regex patterns.

3. **Runtime state read through a data source.** `openobserve_composite_alert`
   exposes `evaluation.evaluated_at`, which moves on every evaluation. That is an
   output diff, not resource drift, and is expected.

   A related trap: a data source that reports on a *relationship* only depends
   on whatever it interpolates. `openobserve_composite_alert_references` takes
   the child's `alert_id`, so Terraform is free to read it before the composites
   exist, and it returns an empty list on the first apply. Add an explicit
   `depends_on` covering the other end of the relationship.

4. **A field the server rewrites.** Role and group names outside `[a-zA-Z0-9_]`
   are rewritten server-side; the provider blocks these during `plan`, but a
   pre-existing resource imported with such a name will never settle. Rename it.

5. **On-call state the server rewrites.** Adding or removing a team member
   re-slots people into rotations (a generated `Primary`/`Secondary` for a team
   with none, an append for a team still on simple rotations, removal from every
   rule on leaving), and a policy whose ladder is still the server's generated
   shape is regenerated whenever the rotations change. Each shows as a diff the
   next apply undoes. Put every member on a rotation in
   `openobserve_oncall_schedule`, build `members` from the member resources, and
   write a ladder of your own; see `references/oncall.md`.

6. **A setting an older server drops.** A server older than an alert setting
   accepts the request and ignores the field. The provider reports `The server
   did not keep this setting` with the version it needs (a warning on create,
   an error on update) instead of an inconsistent result, and the next plan
   keeps showing the change. Upgrade the server or remove the attribute.

7. **A fleet configuration read by a user without write access.** The server
   masks credentials in the YAML, so `yaml` differs on every plan. Grant write
   access on `fleet_configs`.

8. **A stream written by two resources at once.** `openobserve_stream` and
   `openobserve_stream_pattern_association` both write the stream's settings;
   interpolate `stream_name` so they are ordered.

9. **A stale local metastore.** Against a single-node dev server, SQLite
   `code: 517` is write contention rather than an API error. Use
   `terraform apply -parallelism=1`.

## 8. The verification lifecycle

A change is not verified until all five pass:

1. `terraform apply` succeeds
2. `terraform apply` again reports no changes
3. `terraform plan` reports no changes
4. `terraform state rm` then `terraform import`, then one apply, then a clean plan
5. `terraform destroy` succeeds, and re-running it is not an error

Most bugs surface at steps 3 and 4. A configuration that applies once is not a
working configuration.

For destroy ordering specifically, remember that a composite alert blocks the
deletion of any alert it names as a child. Terraform gets that ordering right
only if the expression interpolates the child's `alert_id`.

Step 5 for downtimes: destroying a downtime that has already corrected SLO
slices does not delete it. The provider cancels it, moves it to the `default`
folder, drops it from state with a warning, and the server's retention removes
it later. Keep test downtimes' `slos` targets in the future if you need a
clean teardown.
