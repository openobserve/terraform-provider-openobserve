---
name: openobserve-terraform
description: Write, review, and debug Terraform or OpenTofu configuration for OpenObserve using the openobserve/openobserve provider. Covers streams, folders, dashboards, alerts (SQL, PromQL, aggregation, SLO, composite, anomaly), downtimes, service level objectives, on-call (teams, schedules, escalation policies, routing, incident integrations), status pages, scheduled reports, saved views, pipelines, VRL functions, pipeline destinations, synthetic monitoring, ingestion tokens, sensitive-data redaction and cipher keys, fleet management for OpenTelemetry collectors, organization and password settings, users, service accounts, roles, and groups, plus import, drift, and decoding OpenObserve API errors. Use whenever a task involves the openobserve Terraform provider, an openobserve_* resource or data source, or managing OpenObserve configuration as code.
---

# OpenObserve Terraform provider

Everything here was verified against a live OpenObserve server. Where a rule is
stated, it is because the server rejected the alternative.

## Before writing anything

Two questions decide most of the work:

1. **Which resource?** See the inventory below.
2. **Is this open source or Enterprise, which version, and which features are
   switched on?** The inventory below marks each resource. In short: roles and
   groups need Enterprise with OpenFGA; synthetics and status pages need
   synthetics on, on either edition (`ZO_SYNTHETICS_ENABLED`, on by default
   since v1.2.0-rc1, off by default before); anomaly alerts, downtimes,
   on-call, incident integrations, regex patterns, cipher keys, fleet, the
   password policy and alert calibration need Enterprise; pipeline
   destinations need Enterprise or Cloud; incident integrations also need
   `O2_INCIDENTS_ENABLED=true`. Streams, dashboards, alerts, SLOs, pipelines,
   reports, saved views and organization settings work on both editions with
   no flag.

If the answer to either is unclear from the task, read the relevant reference
file before writing HCL. Guessing at the shape of `query_condition`, an SLO
indicator, or a dashboard panel is the single most common way to produce
configuration that plans cleanly and then fails on apply.

## Provider setup

```hcl
terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "~> 1.8"
    }
  }
}

provider "openobserve" {
  endpoint = "https://openobserve.example.com"
  username = "admin@example.com"
  password = var.oo_password
  org_id   = "default"
}
```

Prefer the environment for credentials: `OPENOBSERVE_ENDPOINT`,
`OPENOBSERVE_USERNAME`, `OPENOBSERVE_PASSWORD`, `OPENOBSERVE_ORG_ID`. Every
resource except two takes an optional `org_id` that falls back to the
provider's, and it is `RequiresReplace` because an object cannot move between
organizations. The exceptions: `openobserve_organization` has no `org_id`, and
`openobserve_password_policy` lives on the `_meta` organization, defaults to
it, and accepts nothing else.

On an organization with API rate limits (HTTP 429 `rate_limit_exceeded`), the
provider retries refused requests on its own (`max_retries`, default 5). For a
large configuration, also set `max_requests_per_second` in the provider block
(provider 1.11.0+), or `OPENOBSERVE_MAX_REQUESTS_PER_SECOND`.

The provider is published to both registries:

- Terraform: `registry.terraform.io/providers/openobserve/openobserve`
- OpenTofu: `search.opentofu.org/provider/openobserve/openobserve`

The `source` address is the same for both. It speaks plugin protocol 6.0, so it
needs Terraform 1.0+ or any OpenTofu version.

## Resource inventory

42 resources:

| Resource | Purpose |
|---|---|
| `openobserve_organization` | Organizations. Create and rename only; there is no delete API |
| `openobserve_org_settings` | An organization's settings. Only the attributes set are managed |
| `openobserve_stream` | Streams: retention, partitioning, indexing |
| `openobserve_folder` | Folders for dashboards, alerts, reports, synthetics and downtimes. SLOs live in **alert** folders |
| `openobserve_dashboard` | A dashboard from a JSON document, any schema version |
| `openobserve_saved_view` | A saved view of the logs, traces or metrics explorer |
| `openobserve_report` | A scheduled dashboard report, by email or cache-only |
| `openobserve_user` | Users and their membership of an organization |
| `openobserve_service_account` | Service accounts with API tokens and rotation |
| `openobserve_role` † | Custom roles and their permissions |
| `openobserve_group` † | User groups and the roles they grant |
| `openobserve_password_policy` § | The instance-wide password policy, on the `_meta` organization |
| `openobserve_alert_template` | Notification message templates |
| `openobserve_alert_destination` | Webhook, email, and SNS destinations |
| `openobserve_alert` | Scheduled and real-time alerts (SQL, PromQL, aggregation, SLO) |
| `openobserve_composite_alert` | Alerts that combine other alerts through a boolean expression |
| `openobserve_anomaly_alert` § | Alerts on values that leave a band trained from history |
| `openobserve_alert_calibration_config` § | How often alert calibration reviews an organization's alerts |
| `openobserve_downtime` § | Maintenance windows that mute alerts and checks and correct SLOs |
| `openobserve_slo` | Service level objectives |
| `openobserve_oncall_team` § | An on-call team |
| `openobserve_oncall_team_member` § | One person on a team |
| `openobserve_oncall_schedule` § | A team's rotations and shift rules (one per team) |
| `openobserve_oncall_escalation_policy` § | Who a team pages, when, and how (one per team) |
| `openobserve_oncall_team_channel` § | The destinations a team's pages post to |
| `openobserve_oncall_ownership_rule` § | A team's claim on services or other dimensions |
| `openobserve_oncall_routing_config` § | The organization's default team |
| `openobserve_incident_integration` § | An endpoint Grafana, Alertmanager or any webhook sender uses to open incidents |
| `openobserve_function` | VRL or JavaScript transforms used by pipelines |
| `openobserve_pipeline_destination` | An external endpoint a pipeline forwards to (Enterprise or Cloud) |
| `openobserve_pipeline` | A graph that transforms records in flight |
| `openobserve_ingestion_token` | A credential for a collector or agent sending data in |
| `openobserve_regex_pattern` § | A regex pattern for sensitive-data redaction |
| `openobserve_stream_pattern_association` § | A pattern applied to one stream field, with its policy |
| `openobserve_cipher_key` § | A key for the `encrypt` and `decrypt` SQL functions |
| `openobserve_synthetic` ‡ | An HTTP, TCP, TLS, SSH, or browser check run from probe locations |
| `openobserve_status_page` ‡ | A public status page built from synthetic checks |
| `openobserve_status_page_domain` ‡§ | A custom domain for a status page |
| `openobserve_fleet` § | A fleet of OpenTelemetry collectors |
| `openobserve_fleet_config` § | A collector configuration, published as immutable versions |
| `openobserve_fleet_token` § | An enrollment token for collectors |
| `openobserve_fleet_settings` § | An organization's fleet defaults (one per organization) |

37 data sources: singular and plural forms of most of the above, plus
`openobserve_user_roles`, `openobserve_resources` †,
`openobserve_composite_alert_references`, `openobserve_pipelines`,
`openobserve_ingestion_tokens`, `openobserve_rum_token`,
`openobserve_synthetic_locations` ‡, `openobserve_oncall_team(s)` § and
`openobserve_oncall_schedule_presets` §.

† Enterprise with OpenFGA (`ZO_OPENFGA_ENABLED=true`). On open source these
return a diagnostic naming the feature, not a bare HTTP 403.

‡ Requires `ZO_SYNTHETICS_ENABLED`, on by default since OpenObserve v1.2.0-rc1
and off by default before it. When it is off the routes are not
registered at all, so every path answers 404 and a missing check is
indistinguishable from a disabled feature. The provider detects this and says
which it is.

§ Requires OpenObserve Enterprise: v1.1.0 or later for anomaly alerts and
status page domains, v1.2.0-rc1 or later for downtimes, and v1.2.0 or later for
on-call, incident integrations, fleet, the password policy and alert
calibration. Regex patterns, pattern associations and cipher keys are older
Enterprise features; the provider is tested against v1.2.0. On-call, fleet
and alert calibration are on by default; incident integrations need
`O2_INCIDENTS_ENABLED=true`. Against open source, an older release, or a server
with the feature off, these return a diagnostic saying which.

Every resource supports `terraform import`.

## Where to read next

Load the reference file for the area being worked on. They are detailed on
purpose; do not reconstruct their content from memory.

| Task | Read |
|---|---|
| Streams, retention, partitioning, folders | `references/streams-and-folders.md` |
| Dashboards, panel JSON, chart bindings | `references/dashboards.md` |
| Any alert: SQL, PromQL, aggregation, thresholds, scheduling, per-group, recovery | `references/alerts.md` |
| Alerts that combine other alerts | `references/composite-alerts.md` |
| Anomaly alerts | `references/anomaly-alerts.md` |
| Downtimes and maintenance windows | `references/downtimes.md` |
| On-call teams, schedules, escalation, routing, incident integrations | `references/oncall.md` |
| SLOs, indicators, error budgets, burn-rate alerts | `references/slos.md` |
| Pipelines, VRL functions, pipeline destinations | `references/pipelines.md` |
| Synthetic checks, the check budget, browser journeys | `references/synthetics.md` |
| Status pages, scheduled reports, saved views | `references/status-pages-and-reports.md` |
| Regex redaction patterns, stream associations, cipher keys | `references/data-protection.md` |
| Fleet management for OpenTelemetry collectors | `references/fleet.md` |
| Organization settings, password policy, alert calibration, RUM token | `references/org-settings.md` |
| Ingestion tokens, and why they cannot be deleted | `references/ingestion-tokens.md` |
| Users, service accounts, roles, groups, permissions | `references/iam.md` |
| Importing existing objects, or a plan that will not settle | `references/import-and-drift.md` |
| An API error you want decoded | `references/errors.md` |
| Installing the community alert library | `references/alert-library.md` |

Runnable configuration is in `examples/`. `scripts/dev-server.sh` starts a
throwaway OpenObserve in Docker for verifying a change against a real server.

## The mental model

OpenObserve's API is not uniformly shaped, and the provider exists largely to
absorb that. Four patterns recur, and recognising them explains most of the
provider's behaviour:

**Deltas, not desired state.** Stream list settings and role permissions take
`{add, remove}` rather than an absolute value, so those resources read before
every write.

**Adjacently tagged enums.** A discriminant and its payload sit in sibling keys:
`{"sli_type": "count", "config": {...}}`. SLO indicators do this twice over.

**Separate endpoints for single fields.** Enabling an SLO, moving an alert
between folders, and rotating a service account token are each their own
endpoint. Writing the field into the update body silently does nothing.

**Read and write shapes differ.** Partition keys are sent as an array and
returned as a map keyed by level. Dashboards are sent bare and returned inside a
versioned envelope. Composite expressions are sent as written and stored
canonicalized.

## Rules that prevent most failures

These are the ones worth knowing before reading anything else.

**An alert needs a destination, and a destination needs a template.** A
destination created without a template becomes a pipeline destination and cannot
be used by an alert. Always create the pair.

**A stream must exist before an alert can query it.** Creating an alert against
a stream that does not exist fails with a bare `HTTP 404: Stream <name> not
found`. In a live system ingestion creates streams; in a fresh org, declare them.

**SLOs live in alert folders. Synthetics do not.** There is no SLO folder type,
so `folder_id` on an `openobserve_slo` refers to a folder with
`folder_type = "alerts"`. Synthetics *do* have their own type, and pointing a
check at an alert folder fails with an opaque
`FOREIGN KEY constraint failed (787)`. The five types are `dashboards`,
`alerts`, `reports`, `synthetics` and `downtimes`.

**An SLO alert has no count gate.** Omit `trigger_condition.threshold` and
`operator` entirely. Every other family uses them; this one rejects them.

**A composite alert accepts no query or schedule.** No `stream_name`, no
`query_condition`, no `period`, `frequency` or `threshold`. `silence` and
`pending_period_sec` are the only scheduling attributes it takes.

**A partition key cannot also be a secondary index field.** Keep the two lists
disjoint.

**A pipeline's function and destination must be referenced, not named.** Writing
`openobserve_function.x.name` rather than `"x"` is what orders creation and
teardown. The server refuses to delete either while a pipeline still uses it.

**Role and group names outside `[a-zA-Z0-9_]` are silently rewritten** by the
server. The provider rejects them during `plan` rather than tracking a name that
does not exist.

**Threshold `value` is a string in HCL.** The provider sends it as a JSON number
when it parses as one and a JSON string otherwise, so `value = "100"` is the
number 100 and `value = "error"` is the string. An aggregation's `having.value`
must be numeric.

**Expect one diff on the first plan after `terraform import`.** Import populates
state from the server with no configuration to compare against. Applying
converges and recreates nothing.

**An ingestion token cannot be deleted, and its name cannot be reused.** There
is no delete endpoint, so removing the resource disables the token instead and
leaves the record behind. Because names are unique, re-adding a token with the
same name then fails. Cycling a credential means a new name, not the old one.

**A deleted stream blocks its own name for up to an hour.** Deletion marks the
stream and the data retention job clears the marker, on
`ZO_COMPACT_DATA_RETENTION_INTERVAL` (3600s by default). Until then, recreating
it fails with `stream [name] is being deleted`. This makes destroy-then-apply
cycles fail on streams, which is expected rather than a provider bug.

**A synthetic check's run time is capped by a fixed budget, not by its
schedule.** `ZO_SYNTHETICS_MAX_CHECK_BUDGET_SECS` (840s) bounds
`combos x (attempts x per_attempt + retries x wait_before_retry_secs)`. Running
a check hourly does not buy it more room than running it every minute.

**Operators mean different things in the five places they appear**, and
conflating them is the easiest way to write an alert that will not apply:

| Where | Word operators? | `value` |
|---|---|---|
| `trigger_condition.operator` | **No, symbols only.** A threshold compares a count to a number | n/a, uses `threshold` |
| `slo_condition.operator` | No, `>` and `>=` only | n/a, uses `critical` |
| `aggregation.having` | Yes, PascalCase | **Required, and must parse as a number**, whatever the operator |
| `promql_condition` | Yes, PascalCase | May be omitted; the provider sends `""` |
| `conditions` (a JSON string) | Yes, **either** spelling | **Required**, even for a unary operator |

The word operators are `Contains`, `NotContains`, `IsNull`, `IsNotNull`,
`IsEmpty`, `IsNotEmpty`.

`aggregation threshold (having.value) is not numeric` is about the **value**,
not the operator: `operator = ">="` with `value = "boom"` produces it, and a
unary operator with a numeric value is accepted. The provider now catches both
cases during `plan`.

`Failed to parse V1 conditions: data did not match any variant of untagged enum
ConditionList` means the `conditions` document did not parse, and it names
nothing. Any of these produce it: a missing `value` or `column`, an unknown
operator, an unrecognized top-level key, `{}`, or the UI's
`filterType`/`logicalOperator` group shape, which the API does not accept.

**`pending_period_sec` is a top-level alert attribute**, a sibling of
`trigger_condition`, not a field inside it.

**Some resources take over something the server already has.** A team's
schedule and escalation policy exist as soon as the team does, and an
organization has exactly one routing config, fleet settings, alert calibration
config, set of org settings, and (on `_meta`) password policy. These resources
adopt and overwrite on create rather than failing. Destroy differs and is worth
checking per resource: the schedule saves an empty schedule, the escalation
policy goes back to the server's whole-team ladder, the routing config clears
the default team, and `openobserve_password_policy`,
`openobserve_fleet_settings` and `openobserve_alert_calibration_config` leave
the server's values alone unless `reset_on_destroy = true`.
`openobserve_org_settings` only ever drops from state.

**On-call is built in dependency order, and references are what enforce it.**
A member must be on the team before a shift rule names them, a policy names
rotations by the `id` given in the schedule, and the server refuses to delete a
team that is the routing default or that an alert names. Build
shift-rule `members` from the member resources, reference rotation IDs through
`openobserve_oncall_schedule.x.rotation[n].id`, and reference
`openobserve_oncall_team.x.id` everywhere; Terraform then creates and destroys
in an order the server accepts.

**Emails are compared ignoring case, and the configured spelling is kept.**
The server lowercases emails, so `Jane@Example.com` in configuration is
`jane@example.com` on the server. Users, on-call members, and role and group
memberships all match case-insensitively and keep what you wrote, so the
server's lowercase spelling never shows up as a diff.

**A read right after a write can be stale on a cluster.** Several OpenObserve
caches refresh in the background on every node, including the one that took
the write. The provider retries the read-back after writes to users, streams
and stream pattern associations until the planned values show up, for up to
15 seconds (30 for associations). If a value still has not shown up by then,
the apply fails (for users, with an error naming the value), and running apply
again finishes the change.

## Verifying work

The provider's own test suite treats a change as unverified until five steps
pass. Apply the same standard to configuration:

1. `terraform apply` succeeds
2. `terraform apply` again reports no changes
3. `terraform plan` reports no changes
4. `terraform state rm` then `terraform import`, then one apply, then a clean plan
5. `terraform destroy` succeeds, and re-running it is not an error

Most bugs surface at steps 3 and 4, not step 1. A configuration that applies once
is not a working configuration.

Against a local single-node server, use `terraform apply -parallelism=1`. SQLite
`code: 517` is metastore write contention, not an API error.

## Style when writing configuration for a user

- Reference resources rather than hardcoding IDs. `openobserve_alert.x.alert_id`
  is what tells Terraform about ordering; a literal ID silently loses it, which
  matters most for composite alerts and SLO alerts.
- Put alerts and SLOs in a named folder rather than `default`. Folders are how
  OpenObserve scopes permissions.
- Set `tags` and `priority` on alerts. They cost nothing and make a large
  installation navigable.
- Do not set `owner`, `last_triggered_at`, `updated_at` or other server-managed
  fields. They are computed.
