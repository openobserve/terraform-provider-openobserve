# Alerts

`openobserve_alert` covers scheduled and real-time alerts across four query
types. Three neighbours are separate resources with their own reference files:

| Resource | Read |
|---|---|
| `openobserve_composite_alert` | `composite-alerts.md` |
| `openobserve_anomaly_alert` (Enterprise v1.1.0+) | `anomaly-alerts.md` |
| `openobserve_downtime` (Enterprise v1.2.0-rc1+) | `downtimes.md` |

Alerts use the v2 API (`/api/v2/{org}/alerts`). This file describes provider
1.8.0 against OpenObserve v1.2.0.

An alert has two halves:

- `query_condition` says **what to measure**
- `trigger_condition` says **when that measurement is a problem**

Everything else, from destinations and templates to tags, hangs off those two.

---

## 1. Templates and destinations come first

An alert cannot exist without somewhere to send its notification.

```hcl
resource "openobserve_alert_template" "slack" {
  name = "slack"
  type = "http" # http | email | sns
  body = jsonencode({
    text = "{alert_name} fired on {stream_name} at {alert_start_time}\n{alert_url}"
  })
}

resource "openobserve_alert_destination" "slack" {
  name     = "slack-platform"
  type     = "http"
  url      = var.slack_webhook_url
  method   = "post" # post | put | get
  template = openobserve_alert_template.slack.name
}
```

> **A destination without a template becomes a pipeline destination and cannot
> be used by an alert.** Always create the pair.

### Template placeholders

`{alert_name}`, `{stream_name}`, `{org_name}`, `{alert_start_time}`,
`{alert_end_time}`, `{alert_url}`, `{rows}`.

`{rows}` expands the alert's own `row_template` once per matched record, so the
per-row formatting lives on the alert and the envelope lives on the template.

### Destination requirements by type

The provider checks these during `plan` rather than letting the apply fail.

| `type` | Required |
|---|---|
| `http` | `url` |
| `email` | `emails`, each belonging to a user in the organization |
| `sns` | `sns_topic_arn` and `aws_region` |

### `is_default` is server-decided

OpenObserve marks a template as the organization default when it is the only
one, whatever you set. The provider treats the field as computed so this does
not become permanent drift.

### `kind`: custom or content (provider 1.9.0+)

A `custom` template's `body` is sent to the destination as written. A
`content` template's `body` is a content spec, a JSON object with at least a
`title` (plus `body`, `fields`, `links`, `rows`), that the server renders into
each destination's own message format.
Unset, the server's kind is kept: `custom` on create, the stored kind on update.
Before 1.9.0 the provider could not set it, so a Terraform-made template was
always `custom`. Needs OpenObserve v1.0.0 or later.

### Destination `metadata` (provider 1.5.0+)

A sensitive map of strings stored with a webhook (`http`) destination; other
types do not keep it. OpenObserve keeps credentials there (a PagerDuty routing
key, for example) and the UI records its own keys such as `prebuilt_type` and
`render_format`. Left unset, the server's map is kept across updates; `{}`
clears it. Before 1.5.0 every update also cleared `output_format` and
`destination_type_name`, which left a prebuilt destination made in the UI
marked prebuilt but no longer formatted as one. Those are now sent back as the
server holds them.

### Prebuilt templates

The server ships read-only templates (`prebuilt_slack`, `prebuilt_pagerduty`,
`prebuilt_msteams`, and others). Reference them rather than recreating:

```hcl
data "openobserve_alert_template" "slack" {
  name = "prebuilt_slack"
}
```

---

## 2. The four query types

### `sql`

An aggregate compared against a threshold.

```hcl
query_condition {
  type = "sql"
  sql  = "SELECT count(_timestamp) AS total FROM \"app_logs\" WHERE level = 'error'"
}
```

### `custom`

UI-style conditions as a JSON document. Use `jsonencode()`.

```hcl
query_condition {
  type = "custom"
  conditions = jsonencode({
    or = [
      { column = "status", operator = "=", value = "failed", ignore_case = false },
    ]
  })
}
```

Groups nest by putting an `or`/`and` object where a condition would go:

```hcl
conditions = jsonencode({
  and = [
    { column = "status", operator = ">=", value = 500, ignore_case = false },
    { or = [
      { column = "service", operator = "=", value = "checkout", ignore_case = false },
      { column = "service", operator = "=", value = "cart", ignore_case = false },
    ] },
  ]
})
```

`not` is the third form, and it holds a single object rather than an array.

> The UI's `filterType`/`logicalOperator` group shape is **not** accepted bare.
> Sending it returns
> `422 Failed to parse V1 conditions: data did not match any variant of untagged
> enum ConditionList`. Use the nesting above, or wrap the group as a v2
> document:
>
> ```hcl
> conditions = jsonencode({
>   version = 2
>   conditions = {
>     filterType      = "group"
>     logicalOperator = "AND"
>     conditions = [
>       { filterType = "condition", column = "level", operator = "=", value = "error", logicalOperator = "AND" },
>     ]
>   }
> })
> ```
>
> The wrapped form applies and plans clean on v1.2.0, and is the same document
> an `openobserve_pipeline` condition node takes (provider 1.5.0+), so one
> condition can move between the two unchanged.

`conditions` is stored as written (provider 1.4.3+). Before that it was
re-marshalled (keys sorted, whitespace removed, `2.0` written as `2`), so a
pretty-printed `file()` failed with `Provider produced inconsistent result
after apply`. A state written by an older provider can show one in-place
update of the attribute on the first plan after upgrading.

`custom` is also the family that supports `aggregation`; see section 6.

#### Operators, and their exact spelling

```
=  !=  >  >=  <  <=  Contains  NotContains  IsNull  IsNotNull  IsEmpty  IsNotEmpty
```

**That list is not one contract, it is four.** The operator attributes differ
in which operators they accept and what `value` has to be:

| Where | Word operators? | Spelling returned | `value` |
|---|---|---|---|
| `trigger_condition.operator` | **No. Symbols only** | as sent | n/a, uses `threshold` |
| `slo_condition.operator` | No. `>` and `>=` only | as sent | n/a, uses `critical` |
| `aggregation.having` | Yes, PascalCase | as sent | **required**, and must parse as a number |
| `promql_condition` | Yes, PascalCase | as sent | may be omitted; provider sends `""` |
| `conditions` (JSON string) | Yes, **either** spelling | always snake_case | **required**, even when ignored |

`trigger_condition` compares a row count to a number, so a word operator has
nothing to mean. The API accepts it and then fails while storing:

```
HTTP 500: DbError# PutAlert# cannot convert contains into a trigger threshold
operator
```

The provider rejects it during `plan` instead, so you should not see that 500.

`having.value` must be present and must parse as a number, whatever the
operator: an aggregate is a number. That is a constraint on the **value**, not
the operator. `operator = ">="` with `value = "boom"` fails, and a unary
operator with a numeric value is accepted. Omitting the value sends `""`, which
fails the same way:

```
HTTP 400: Invalid aggregation warning value: aggregation threshold
(having.value) is not numeric
```

The provider now rejects both a missing and a non-numeric `having.value` during
`plan`, so you should not see that 400 either.

The `conditions` document is governed by none of the above. It reaches the
server as written and is parsed by the storage model behind the untagged V1
`ConditionList`, which accepts either spelling and rewrites what it stores.

> The echoed snake_case used to be a hard failure. Up to and including 1.4.0
> the provider stored what came back, so `operator = "Contains"` produced
> `Provider produced inconsistent result after apply` and could not be applied
> at all. Later versions keep the configured spelling. On an affected version
> the workaround is to write the operator in snake_case, which round-trips.

The provider sends `conditions` exactly as you wrote it. The server does not
store it that way, which is the thing to plan around. Its `Condition` type
declares `value` as non-optional, so a missing key fails to parse before any
operator logic runs:

```
HTTP 422: Failed to deserialize the JSON body into the target type:
Failed to parse V1 conditions: data did not match any variant of untagged enum
ConditionList
```

Note the error names neither the field nor the operator, so it is worth
recognising by shape.

### What else the round trip changes

Operator spelling is the only rewrite the provider repairs. These are not
repaired, and each one produces a mismatch that fails the apply:

| You write | The server stores |
|---|---|
| a bare array, `[{...}]` | `{"and":[{...}]}` |
| a nested bare array, `{"or":[[{...}]]}` | `{"or":[{"and":[{...}]}]}` |
| any key it does not know, such as `id` | dropped |
| **both** a top-level `or` and a top-level `and` | **only the `or`; the `and` branch is silently discarded** |

The last row is the dangerous one: it returns HTTP 200 having thrown away half
your predicate. Terraform then fails the apply, which is the only reason you
find out. **Write one top-level key.** Combine with nesting instead:

```hcl
conditions = jsonencode({
  and = [
    { column = "status", operator = ">=", value = 500, ignore_case = false },
    { or = [
      { column = "service", operator = "=", value = "checkout", ignore_case = false },
      { column = "service", operator = "=", value = "cart", ignore_case = false },
    ] },
  ]
})
```

These rewrites are deliberately left to surface rather than be absorbed: a
dropped branch is a changed predicate, not a change of spelling, and hiding it
would mean quietly monitoring something other than what the configuration says.

```hcl
conditions = jsonencode({
  or = [
    # value = "" is required even though IsNotEmpty ignores it
    { column = "trace_id", operator = "IsNotEmpty", value = "", ignore_case = false },
  ]
})
```

Whereas the modelled attributes take the omission:

```hcl
promql_condition {
  column   = "value"
  operator = "IsNotEmpty"
  # no value; the provider sends ""
}
```

### `promql`

```hcl
query_condition {
  type   = "promql"
  promql = "avg by (instance) (rate(node_cpu_seconds_total{mode!=\"idle\"}[5m]))"

  promql_condition {
    column   = "value"
    operator = ">"
    value    = "0.9"
  }
}
```

`column` is almost always `"value"`, which is the PromQL result value.

### `slo`

Reads a precomputed objective instead of running a query. Covered fully in
`slos.md`, because its rules differ from every other family.

```hcl
query_condition {
  type = "slo"

  slo_condition {
    slo_id   = openobserve_slo.checkout_availability.slo_id
    kind     = "error_budget"
    operator = ">"
    critical = 90
    warning  = 75
  }
}
```

---

## 3. Threshold value encoding

`value` is a string in HCL, and the provider decides the JSON type: anything
that parses as a number is sent as a JSON number, anything else as a JSON
string.

| HCL | JSON sent |
|---|---|
| `value = "100"` | `100` |
| `value = "1.5"` | `1.5` |
| `value = "error"` | `"error"` |

It round-trips unchanged either way, so this never shows as drift.

`ignore_case = true` makes a string comparison case-insensitive. It applies to
`promql_condition`, to `aggregation.having`, and to conditions inside a `custom`
`conditions` document.

> **An aggregation's `having.value` must be numeric.** An aggregation aggregates
> numbers, so a string threshold is rejected:
>
> `Invalid aggregation warning value: aggregation threshold (having.value) is not numeric`

---

## 4. Trigger condition

```hcl
trigger_condition {
  period             = 15        # lookback window, minutes
  operator           = ">="      # symbols only; see section 2
  threshold          = 100
  warning_threshold  = 50
  notify_on_warning  = false     # record warnings without paging
  frequency          = 5         # evaluate every N minutes
  frequency_type     = "minutes" # minutes | cron
  cron               = ""
  timezone           = "UTC"
  silence            = 60        # stay quiet N minutes after firing
  align_time         = true      # snap windows to period boundaries
  tolerance_in_secs  = 0
}
```

### `pending_period_sec` is NOT in this block

It is a **top-level attribute on the resource**, a sibling of
`trigger_condition` rather than a field inside it:

```hcl
resource "openobserve_alert" "x" {
  name               = "checkout_errors"
  pending_period_sec = 60          # here

  trigger_condition {
    period    = 10
    operator  = ">="
    threshold = 1
    frequency = 5
  }
}
```

Putting it inside `trigger_condition` fails during `plan` with
`An argument named "pending_period_sec" is not expected here`.

The condition has to hold continuously for this many seconds before the alert
fires. It is how you stop a single spiky evaluation paging someone: set it to a
small multiple of `frequency` so a transient breach that recovers on the next
evaluation never notifies.

Defaults to 0, meaning fire on the first breach. Negative values are rejected
during `plan`.

**It is meaningless on a real-time alert** and the provider rejects the
combination, because a real-time alert evaluates per record and has no notion of
a condition persisting across evaluations.

For cron scheduling:

```hcl
trigger_condition {
  frequency_type = "cron"
  cron           = "0 */10 * * * *" # SIX fields
  timezone       = "America/New_York"
  period         = 10
  operator       = ">="
  threshold      = 1
  silence        = 30
}
```

> **Cron expressions have six fields, seconds first:**
> `sec min hour day-of-month month day-of-week`.
>
> A five-field cron fails, and confusingly so. The server replaces a **leading**
> `*` with the current second, to spread scheduling load, so `*/10 * * * *` is
> rewritten to `4 /10 * * * *` and then fails to parse:
>
> `{"code":400,"message":"4 /10 * * * *\n           ^\n"}`
>
> Write `0 */10 * * * *` to run every ten minutes on the minute. Writing
> `* */10 * * * *` is also valid and opts into the load-spreading rewrite, at
> the cost of the stored value differing from what you wrote.

`is_real_time = true` on the alert evaluates as matching data arrives rather
than on a schedule. A real-time alert cannot be a composite child, because it
produces no scheduled state for a composite to read, and it takes none of the
recovery settings in section 9 (`runbook_url` and `oncall_team` are fine).

### `operator` and `threshold` keep the server's value when unset

Both are Optional and Computed. On a new alert an unset `operator` is sent as
`>=` and an unset `threshold` as `1` (an SLO alert gets `=` and `0`, its
non-gate). On an existing alert, unset means "keep what the server holds", so
a threshold edited in the UI is not reset by an unrelated change. The same
applies to `aggregation.group_by`. Before provider 1.5.0 every update reset
them.

---

## 5. Warning thresholds

Every family supports a second, less severe level that shares the operator of
the critical one. Omit it for a single-level alert.

| Family | Critical | Warning |
|---|---|---|
| Threshold | `trigger_condition.threshold` | `trigger_condition.warning_threshold` |
| Aggregation | `aggregation.having.value` | `aggregation.warning_value` |
| PromQL | `promql_condition.value` | `promql_warning_value` |
| SLO | `slo_condition.critical` | `slo_condition.warning` |

The warning must be strictly **less severe** than the critical, which is
operator-dependent: `>` needs a smaller value, `<` a larger one. `=`, `!=` and
`contains` reject a warning outright, having no ordering.

`notify_on_warning = false` records warnings in history and the UI without
paging. Useful for "wake me only on critical".
To route warnings elsewhere rather than mute them, use `warning_destinations`
(section 9).

> **Trap.** `warning_threshold` is **rejected** on aggregation alerts:
>
> `warning_threshold is not supported on aggregation alerts: the count threshold is coverage, not severity, use aggregation.warning_value instead`

### Two alerts that should be one

A common pattern in hand-written alert sets is a "high" alert at 80 and a
"critical" alert at 90 with otherwise identical queries. Both fire at 91, so the
same condition pages twice. That is one alert with two levels:

```hcl
query_condition {
  type   = "promql"
  promql = "..." # identical in both original alerts

  promql_condition {
    column   = "value"
    operator = ">="
    value    = "90"
  }

  promql_warning_value = 80
}
```

---

## 6. Simple alerts and multi-alerts

This is the distinction most worth understanding.

A **simple alert** collapses the whole query to one verdict. One alert, one
state, one notification, no matter how many services or series are involved.

A **multi-alert** evaluates each group independently. Every group gets its own
level, its own state row, and its own notifications. One breaching service pages
about that service, instead of a page saying "something, somewhere, is broken".

Each family defines a group differently, so each has its own switch.

### Aggregation: the group is the `group_by` column set

```hcl
query_condition {
  type = "custom"

  aggregation {
    group_by      = ["service"]
    function      = "p95" # avg min max sum count median p50 p75 p90 p95 p99
    multi_alert   = true
    warning_value = 500

    having {
      column   = "duration_ms"
      operator = ">"
      value    = "1000"
    }
  }
}
```

Aggregation multi-alerts require a non-empty `group_by` and an orderable
operator.

> **The `group_by` and `having.column` columns must already be in the
> stream's schema.** OpenObserve v1.2.0 checks this when a `custom` alert is
> saved, and a stream that was only declared in Terraform has `_timestamp` and
> nothing else until data arrives:
>
> `HTTP 400: Group by column service not found on stream app_logs`
>
> (and `Aggregation column <col> not found on stream <stream>` for `having`)
>
> In a fresh organization, ingest one record carrying the column before
> applying the alert. A `sql` alert is not checked this way.

### PromQL: the group is each returned series' label set

```hcl
query_condition {
  type               = "promql"
  promql             = "sum by (pod) (rate(errors_total[5m]))"
  promql_multi_alert = true

  promql_condition {
    column   = "value"
    operator = ">"
    value    = "10"
  }
}
```

The grouping comes from the expression's own `by (...)` clause. There is
deliberately no separate label picker, because one could only ever disagree with
the query.

### SQL alerts with GROUP BY are aggregations in disguise

A SQL alert of the form

```sql
SELECT count(*) AS n, namespace FROM "k8s_events" WHERE ... GROUP BY namespace HAVING n > 0
```

collapses to a single verdict, so twelve breaching namespaces produce one
notification. Rewriting it as a `custom` alert with an `aggregation` block and
`multi_alert = true` gives one notification per namespace.

### Rules every multi-alert follows

These apply to an aggregation multi-alert and a PromQL multi-alert alike. The
server checks them on every save. Apart from `warning_threshold` on an
aggregation alert, which the provider refuses during `plan` whatever the
gate, they arrive as an apply-time 400 with these messages:

| Rule | Server message fragment |
|---|---|
| The count gate must mean "any group": `>= 1` or `> 0` | `cannot be combined with a group-count threshold` |
| `warning_threshold`, if set, must also be "any group" | `cannot be combined with a warning group-count threshold` |
| An ordered operator (`>`, `>=`, `<`, `<=`) in `having` or `promql_condition` | `needs an ordered comparison (>, >=, <, <=)` |
| No `creates_incident = true` | `cannot yet be combined with incident creation` |
| No `multi_time_range` | `cannot be combined with multi-window comparison` |
| A PromQL multi-alert needs `promql_condition` (unless in rule mode) | `per-series alerting needs a PromQL condition` |
| A `custom` aggregation multi-alert needs `group_by` | `requires at least one group_by column` |

### SLO: not yet supported

`slo_condition.multi_alert` exists and is in the server's own struct, but the
server rejects it today:

> `per-group alerting (multi_alert) is not yet supported for SLO alerts; alert on the rollup instead`

The provider keeps the attribute without a plan-time block so it starts working
the moment the server does.

---

## 7. Comparing against history: `multi_time_range`

Each block adds a historical window the current one is compared against:

```hcl
query_condition {
  type = "sql"
  sql  = "SELECT count(*) AS n FROM \"app_logs\""

  multi_time_range {
    offset = "1d"
  }
  multi_time_range {
    offset = "7d"
  }
}
```

It works from a `dynamic "multi_time_range"` block whose `for_each` comes from
a variable (provider 1.2.1+; before that, plan failed with `Received unknown
value, however the target type cannot handle unknown values`). It cannot be
combined with a multi-alert or with PromQL rule mode.

---

## 8. PromQL rule mode

`query_condition.promql_rule_mode = true` evaluates `promql` the way a
Prometheus alerting rule does: every series the expression returns is firing,
so the comparison belongs in the expression itself. Provider 1.6.0+,
OpenObserve v1.2.0-rc1+.

```hcl
resource "openobserve_alert" "error_rate" {
  name               = "checkout-error-rate"
  stream_type        = "metrics" # required
  stream_name        = "errors_total"
  destinations       = [openobserve_alert_destination.slack.name]
  pending_period_sec = 120

  query_condition {
    type               = "promql"
    promql             = "sum by (pod) (rate(errors_total[5m])) > 0.1"
    promql_rule_mode   = true
    promql_multi_alert = true # required by the pending period
  }

  trigger_condition {
    period    = 5
    frequency = 1
    # operator and threshold left at >= 1
  }
}
```

Everything else that would compare is refused, and the provider catches all
of it during `plan`:

| Conflict | Diagnostic summary |
|---|---|
| `type` other than `promql` | `Rule mode needs a PromQL alert` |
| `stream_type` other than `metrics` | `Rule mode needs a metrics stream` |
| `promql_condition`, `promql_warning_value`, `aggregation`, `multi_time_range`, `trigger_condition.warning_threshold` | `Not accepted in rule mode` |
| A trigger other than `>= 1` or `> 0` | `Rule mode fires on any returned series` |
| `pending_period_sec > 0` without `promql_multi_alert = true` | `Rule mode with a pending period is a multi-alert` |
| `pending_period_sec > 0` with `creates_incident = true` | `Rule mode with a pending period cannot open incidents` |

The pending-period rules exist because the server turns on
`promql_multi_alert` by itself when rule mode has a pending period, so that
each series waits out its own period. Writing it explicitly is what keeps the
apply from failing as an inconsistent result. An `= 0` trigger is rewritten by
the server to `>= 1`, which is why it is refused rather than accepted.

The conflict and trigger checks (every row from `Not accepted in rule mode`
down) run on the **planned** values, so they also fire when rule mode was
switched on in the UI and the attribute is unset; the message then says rule
mode is switched on in OpenObserve and the server's value is kept. Unset, the
attribute keeps the server's value as long as the alert stays PromQL, and is
dropped when it stops being one. The server's own messages, for a raw API
call, are `PromQL rule mode requires a PromQL query`, `rule mode requires
stream_type=metrics` and `PromQL rule mode cannot have Critical/Warning value
thresholds or a series-count gate`.

The `openobserve_alert` data source does not report `promql_rule_mode`.

---

## 9. Recovery, runbook and on-call settings

Provider 1.6.0+ manages these (1.5.0 added `notify_on_recovery` and only
preserved the rest), except `warning_destinations`, which provider 1.10.0
added:

| Attribute | What it does | OpenObserve |
|---|---|---|
| `notify_on_recovery` | Notify when a firing alert's condition clears. A multi-alert sends one per recovered group | v1.1.0 |
| `recovery_destinations` | Where the recovery goes, when not to `destinations`. Empty means `destinations` | v1.1.0 |
| `warning_destinations` | Where warning-level notifications go, so warnings reach chat while critical pages. Empty means every level uses `destinations` (provider 1.10.0+) | v1.3.0-rc1 |
| `keep_firing_for` | Seconds the condition must stay clear before recovering, 0 to 86400. Stops a flapping condition paging and recovering every few minutes | v1.1.0 |
| `suppress_repeats` | Notify once per state change instead of on every firing evaluation. `silence` is still checked first | v1.2.0-rc1; **honored on Enterprise only** |
| `runbook_url` | Copied onto every on-call page. `http://` or `https://` with a host, no whitespace, at most 2048 characters | v1.1.0 |
| `oncall_team` | ID of the on-call team to page (`openobserve_oncall_team.x.id`), overriding ownership discovery | v1.1.0, Enterprise with on-call |

```hcl
resource "openobserve_alert" "high_error_rate" {
  # ...
  notify_on_recovery    = true
  recovery_destinations = [openobserve_alert_destination.slack.name]
  warning_destinations  = [openobserve_alert_destination.slack.name]
  keep_firing_for       = 300
  suppress_repeats      = true
  runbook_url           = "https://runbooks.example.com/high-error-rate"
  oncall_team           = openobserve_oncall_team.checkout.id
}
```

### Unset keeps the server's value

OpenObserve replaces the whole alert on update, so the provider reads these
settings just before each update and sends back what the server holds for any
that the configuration leaves unset. A value set in the UI therefore survives
an unrelated change. Set the attribute and it is managed: a change made
elsewhere shows as drift. Removing it from a configuration that set it stops
managing it and leaves the server's value as it is. The same holds for
`destinations` (and, as section 4 says, the trigger's `operator` and
`threshold`).

Three consequences worth knowing:

- **An alert created without them starts from the server default**, which is
  `false`, empty or 0. That includes an alert Terraform *replaces* (a change of
  `stream_type` or `stream_name`), so set `notify_on_recovery` explicitly where
  it must survive a replacement.
- **Clearing a string needs `""`.** `runbook_url = ""` removes the link and
  `oncall_team = ""` goes back to ownership discovery; state keeps `""` and the
  plan stays clean. Deleting the line only stops managing it. The plan
  displays the clear as `-> null`; that is cosmetic.
- **The server forces some of them off.** An unset `recovery_destinations` is
  dropped when `notify_on_recovery` ends up `false`, and unset
  `recovery_destinations`, `keep_firing_for` and `suppress_repeats` are all
  dropped on a real-time alert.

### Warning destinations

`warning_destinations` only matters on an alert with a warning level
(`trigger_condition.warning_threshold`, `aggregation.warning_value`,
`promql_warning_value` or `slo_condition.warning`). Critical, and an alert with
one level, always notifies `destinations`. `notify_on_warning = false` still
silences warnings entirely. Without `recovery_destinations`, a recovery goes
where the firing went: the warning list after a warning episode, both lists
after a critical one, since it may have escalated from a warning. Clear it
with `warning_destinations = []`.

The provider refuses it on a real-time alert, which has no levels. The server
itself accepts the list there and never uses it, so an unset one is kept on
update like on any other alert. With `notify_on_recovery = true`, the server
checks the warning destinations on every save along with `destinations`, and a
PagerDuty, Opsgenie or ServiceNow destination already in `warning_destinations`
may also be named in `recovery_destinations`.

### What is refused, and where

During `plan`:

| Combination | Diagnostic summary |
|---|---|
| `notify_on_recovery = true` on a real-time alert | `Recovery notifications do not apply to a real-time alert` |
| non-zero `keep_firing_for` on a real-time alert | `keep_firing_for does not apply to a real-time alert` |
| `suppress_repeats = true` on a real-time alert | `suppress_repeats does not apply to a real-time alert` |
| `recovery_destinations` on a real-time alert | `recovery_destinations does not apply to a real-time alert` |
| `warning_destinations` on a real-time alert (clear it with `[]`; removing the line leaves the server's list) | `warning_destinations does not apply to a real-time alert` |
| `recovery_destinations` with `notify_on_recovery = false`, or unset on a **new** alert, or unset and `false` on the server | `recovery_destinations needs notify_on_recovery` |
| `keep_firing_for` outside 0 to 86400 | `keep_firing_for out of range` |
| `runbook_url` that is not an http(s) URL with a host, has whitespace, or exceeds 2048 characters | `Invalid runbook_url` |
| `oncall_team` with leading or trailing whitespace | `Leading or trailing whitespace` |

At apply, from the provider: making an alert real-time while the server holds
`notify_on_recovery = true` and the attribute is unset fails with `Recovery
notifications are on for this alert`. The provider does not switch it off
unasked; write `notify_on_recovery = false`.

At apply, from the server, **while `notify_on_recovery` is true**, on every
save including an update that did not touch the destinations:

| Server message fragment | Cause |
|---|---|
| `recovery destination '<d>' is <Platform>, which recovers by closing the ticket its own firing opened` | A PagerDuty, Opsgenie or ServiceNow destination in `recovery_destinations` that is in neither `destinations` nor `warning_destinations`. Put it in one of those, where it already gets the recovery |
| `has no PagerDuty integration key, and a resolve sent without one is discarded` | A PagerDuty destination without its integration key |
| `That needs the firing payload to be a JSON object, and template '<t>' does not render one` | A platform destination whose template does not render a JSON object |

So an update that leaves recovery on can fail on a destination that has not
changed. An `oncall_team` that is not an on-call team ID of the organization
is refused by the server too.

### Older servers drop these silently

A server older than a setting accepts the request and ignores the field.
For `recovery_destinations`, `warning_destinations`, `keep_firing_for`,
`suppress_repeats`, `runbook_url`, `oncall_team` and `promql_rule_mode` (not
`notify_on_recovery`),
rather than `Provider produced inconsistent result after apply`, the provider
reports `The server did not keep this setting`, naming the version it needs
(`v1.1.0`, `v1.2.0-rc1` for `suppress_repeats` and `promql_rule_mode`, or
`v1.3.0-rc1` for `warning_destinations`):
a **warning** on create, so the alert is not tainted and recreated, and an
**error** on update. Upgrade the server or remove the attribute.

### On the data source

`data "openobserve_alert"` reports `notify_on_recovery`,
`recovery_destinations`, `warning_destinations`, `keep_firing_for`,
`suppress_repeats`, `runbook_url` and `oncall_team`, but not
`promql_rule_mode`.

---

## 10. Deduplication

Collapses repeated firings of the same underlying issue.

```hcl
deduplication {
  enabled             = true
  fingerprint_fields  = ["service", "error_code"]
  time_window_minutes = 30
}
```

Leave `fingerprint_fields` empty and the server infers them from the query:
condition fields for `custom`, GROUP BY columns for `sql`, label dimensions for
`promql`.

---

## 11. Folders

Alerts live in alert folders, shared with SLOs.

```hcl
resource "openobserve_folder" "reliability" {
  folder_type = "alerts"
  name        = "Reliability"
}

resource "openobserve_alert" "example" {
  folder_id = openobserve_folder.reliability.folder_id
  # ...
}
```

> **The update endpoint does not move an alert.** `update_alert` passes `None`
> for the folder, so a folder change there is silently dropped. Moving requires
> `PATCH /api/v2/{org}/alerts/move`. The provider issues this automatically when
> `folder_id` changes, so from HCL it simply works, but this is why a hand-rolled
> API script that only calls update appears to lose folder changes.

### How the folder is read back (provider 1.5.0+)

With RBAC and `list_only_permitted`, the org-wide alert list is empty for a
user whose access comes from folder grants, so older providers could not see
which folder held an alert: an import planned a move to the folder it was
already in, and a move made in the UI never showed as drift. The provider now
checks the folder in state first, then lists each alert folder once per run.
If the alert is in no folder the credentials can list, the read keeps the
folder it had and warns `Alert folder not found`; grant the provider's user
read access to that folder.

Import accepts `{org_id}/{alert_id}` or `{org_id}/{folder_id}/{alert_id}`. The
folder in the three-part form is only where the lookup starts.

> **Upgrade note.** An alert whose configuration leaves `folder_id` unset (so
> it defaults to `"default"`) but which was moved to another folder in the UI
> plans a move back to `default` on the first plan after upgrading to 1.5.0 or
> later. That is real drift the provider could not see before. Set `folder_id`
> to the alert's folder to keep it where it is.

---

## 12. Alert names

Rejected, not rewritten, for characters OpenFGA cannot carry: `:`, `#`, `?`,
whitespace, `'`, `"`, `%`, `&` (regex `[:#?\s'"%&]+`), and separately `/`.

Parentheses, hyphens, and dots are fine. Note this differs from role and group
names, which the server silently rewrites instead.

---

## 13. Remaining fields

| Field | Notes |
|---|---|
| `row_template` | Per-record format string expanded into `{rows}` |
| `row_template_type` | `String` (default) or `Json` |
| `context_attributes` | Key/value map available to the template |
| `tz_offset` | Minutes, negative west of UTC |
| `priority` | 1 (most urgent) to 5. Display metadata only; does not affect firing |
| `tags` | Selection tags, for example `prod`, `service:checkout` |
| `creates_incident` | Route through the incident system instead of notifying directly. Refused on any multi-alert, including rule mode with a pending period |
| `workflows` | Workflow IDs to trigger |
| `enabled` | Disabled alerts stay configured but never evaluate |
| `destinations` | Optional and Computed. Unset keeps the server's list across updates, so destinations added in the UI survive; set, it is managed |

Later OpenObserve releases (after v1.2.0) add an incident title template to
alerts. The provider has no attribute for it yet; it sends back whatever the
server holds on every update, so a template set in the UI survives.

> **Every alert needs a destination or a workflow:**
>
> `Alert destination or workflows is required`

---

## 14. A complete alert

```hcl
resource "openobserve_alert" "high_error_rate" {
  name         = "high-error-rate"
  folder_id    = openobserve_folder.reliability.folder_id
  stream_type  = "logs"
  stream_name  = openobserve_stream.app_logs.name
  destinations = [openobserve_alert_destination.slack.name]
  description  = "Error volume above the acceptable rate"

  priority = 2
  tags     = ["prod", "service:checkout"]

  row_template = "service={service} count={total}"

  notify_on_recovery = true
  keep_firing_for    = 300
  runbook_url        = "https://runbooks.example.com/high-error-rate"

  query_condition {
    type = "sql"
    sql  = "SELECT count(_timestamp) AS total FROM \"app_logs\" WHERE level = 'error'"
  }

  trigger_condition {
    period            = 15
    operator          = ">="
    threshold         = 500
    warning_threshold = 100
    notify_on_warning = false
    frequency         = 5
    silence           = 60
  }

  deduplication {
    enabled             = true
    time_window_minutes = 30
  }
}
```

## 15. Reading alerts back

```hcl
data "openobserve_alerts" "all" {}

output "alert_ids" {
  value = { for a in data.openobserve_alerts.all.alerts : a.name => a.alert_id }
}

data "openobserve_alert" "one" {
  name = "high-error-rate"
  # folder_id narrows a name lookup; alert_id looks up by ID instead, and
  # then reports folder_id too (provider 1.5.0+)
}
```

The list includes composite alerts, distinguished by `alert_type == "composite"`.
