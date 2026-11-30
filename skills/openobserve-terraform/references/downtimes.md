# Downtimes

`openobserve_downtime` (provider 1.6.0+) is a maintenance window. While it is
active, alerts, anomaly detections and synthetics checks it covers keep
evaluating but notify nobody, and SLOs it covers have the window excluded or
counted as good.

**Requires OpenObserve Enterprise v1.2.0-rc1 or later.** An open-source or
older server is refused with `Downtimes require OpenObserve Enterprise
v1.2.0-rc1 or later`. A server started with `O2_DOWNTIMES_ENABLED=false`
answers 403 `Downtimes are not enabled`, reported as `Downtimes are disabled
on this server`.

Runnable configuration: `examples/downtimes/`.

```hcl
resource "openobserve_downtime" "db_upgrade" {
  name        = "Checkout DB upgrade"
  folder_id   = openobserve_folder.maintenance.folder_id
  reason      = "Postgres upgrade, CHG-1234"
  show_banner = true

  condition = jsonencode({
    type = "pair", key = "service", operator = "=", value = "checkout"
  })

  target {
    module = "alerts"
  }

  schedule {
    starts_at = "2027-03-06T22:00:00Z"
    ends_at   = "2027-03-07T01:00:00Z"
  }

  notifications {
    destinations = [openobserve_alert_destination.oncall.name]
    events       = ["started", "ending_soon", "ended"]
  }
}
```

---

## 1. Folders

Downtimes have their own folder type, `folder_type = "downtimes"` on
`openobserve_folder` (provider 1.6.0+, same server requirement). `folder_id`
defaults to `default`. Changing it **moves the downtime in place**: the update
endpoint never moves one, so the provider issues a separate move, as it does
for alerts. A create or move needs write access to the folder
(`downtime_folders`); a 403 is reported as `permission denied` with that hint.

---

## 2. Schedules: one-time or recurring

`schedule` is required, and its timestamps are RFC 3339 (`2026-12-01T22:00:00Z`
or with an offset; the configured spelling is kept when it names the same
instant).

| `repeat` | Required | Window |
|---|---|---|
| `none` (default) | `starts_at`, `ends_at` | `starts_at` to `ends_at`, 1 minute to 7 days |
| `daily` | `starts_at`, `start_time_local`, `duration_secs` | `duration_secs` (60 s to 1 day, since windows may not overlap) starting at `start_time_local` (`HH:MM`) in `timezone` |
| `weekly` | as `daily`, plus `weekdays` | the same, on `weekdays`, 1 (Monday) to 7 (Sunday); at most the gap between two chosen days, and never over 7 days |

```hcl
schedule {
  repeat           = "weekly"
  weekdays         = [6, 7]
  starts_at        = "2027-03-06T00:00:00Z" # first day it applies
  ends_at          = "2027-12-31T00:00:00Z" # optional: last day, inclusive, by date in timezone
  timezone         = "Europe/Berlin"        # default UTC
  start_time_local = "02:00"
  duration_secs    = 3600
}
```

Caught during `plan`: a missing `starts_at`, `ends_at` before `starts_at`, a
one-time window outside 1 minute to 7 days (`Window out of range`),
`duration_secs`, `start_time_local` or `weekdays` on a one-time downtime,
`weekdays` on a daily one, a missing `start_time_local`, `duration_secs` or
`weekdays` on a recurring one, and a recurring window longer than the gap
between two starts (`Window longer than the time between repeats`).

On a one-time downtime `duration_secs` is computed: the server sets it to the
span, and the provider plans that value. Do not write it.

Left to the server:

| Server message | Cause |
|---|---|
| `` `<tz>` is not a known IANA timezone. `` | `timezone` is not an IANA name |
| `This schedule never produces a window.` | A recurring schedule whose `ends_at` date leaves no window |
| `The end time is in the past. Pick an end time after now.` | A new or changed schedule with nothing left ahead. **Exception:** a downtime with an `slos` target may lie in the past, because correcting past SLO slices is a legitimate use |

A hardcoded date in configuration eventually trips the last rule on the next
create, so keep start dates in a variable.

---

## 3. Targets

One `target` block per module (`Module chosen twice` otherwise), at least one
(`Missing target`):

| `module` | Narrow by | Mode |
|---|---|---|
| `alerts` | `folder_ids`, `ids`, `tags` (later releases only, see below) | `incident_mode`: `muted` (default) records the incident as muted; `none` opens none |
| `anomaly_detections` | `folder_ids`, `ids` | |
| `synthetics` | `folder_ids`, `ids`, `tags` | |
| `slos` | `folder_ids` (alert folders, where SLOs live), `ids` | `slo_mode`: `exclude` (server default) leaves the minutes out; `count_as_good` counts them as good |

Omitting `folder_ids` covers every folder; omitting `ids` covers every item the
rest selects. Limits: 50 folders, 200 IDs, 16 tags per target.

**Tags on an `alerts` target need an OpenObserve release after v1.2.0.**
v1.2.0 takes tags on `synthetics` only and refuses them on alerts with `Tags
narrow synthetics checks only. Remove the tags from alerts.` The provider lets
both through `plan` (provider 1.8.0+), so this arrives at apply on v1.2.0.
Tags on any other module are refused during `plan`. Tags must be lowercase
and trimmed (`Tag must be lowercase`), because the server stores them that
way.

`slo_mode` on anything but `slos` and a non-default `incident_mode` on
anything but `alerts` are refused during `plan`.

---

## 4. `condition`

A JSON document (build it with `jsonencode()`) that narrows every target whose
module has dimensions, which is all of them except synthetics, to what
matches:

```hcl
condition = jsonencode({
  type = "group", op = "and", items = [
    { type = "pair", key = "service",     operator = "=",  value = "checkout" },
    { type = "pair", key = "environment", operator = "!=", value = "dev*" },
  ]
})
```

A pair takes `key`, `operator` (`=` or `!=`) and `value`; a group takes `op`
(`and` or `or`) and non-empty `items`. The provider checks that shape during
`plan` (`Invalid condition`), and refuses a condition when every target is
synthetics (`Condition has nothing to narrow`).

The server checks the rest:

| Server message fragment | Rule |
|---|---|
| `` `<key>` is not a dimension of this organization `` | Keys are the organization's semantic field group IDs (`GET /api/{org}/alerts/deduplication/semantic-groups`), such as `service`, `environment`, `k8s-namespace`, `host`, `region`. Not raw field names. A default v1.2.0 organization has `environment`, not `env` |
| `Every way to satisfy the condition must include an = pair` | `!=` alone cannot silence everything |
| `can use * only at its end` / `A value cannot be a lone *` | `*` is a trailing prefix wildcard only |
| `The value of ... cannot be empty` | Empty values are refused |
| `at most 3 levels deep` / `at most 32 pairs` | Size limits |

The server lowercases values, so `Checkout` matches `checkout`; the provider
compares by meaning and keeps your spelling.

---

## 5. Notifications and the banner

```hcl
notifications {
  destinations          = [openobserve_alert_destination.oncall.name] # 1 to 10
  events                = ["started", "ending_soon", "ended", "cancelled", "extended"]
  ending_soon_lead_secs = 600 # default
}
```

Omit the block to announce nothing. Inside it, both `destinations` and
`events` are required. With `ending_soon`, the lead must be at least 60
seconds (`Reminder too early`) and no longer than the window (`Reminder longer
than the window`); a full-day recurring window counts as an hour shorter, for
the day the clocks go forward. A destination that does not exist is refused by
the server (`The destination <name> does not exist.`).

`show_banner` (default `true`) shows an org-wide banner while a window is
active.

---

## 6. Lifecycle: the part that differs from every other resource

**`status`** is read on refresh: `scheduled`, `active`, `ended`, `cancelled`,
or `ended_early` (cancelled during a window).

**Destroy cancels first.** The server refuses to delete an active or scheduled
downtime (`This downtime is active or scheduled. Cancel it first.`), so the
provider cancels, then deletes. A window that ended in between is not an
error.

**A downtime that corrected SLO slices cannot be deleted.** The server
answers `This downtime corrected SLO slices. Cancel it instead.` That is any
downtime with an `slos` target one of whose windows has started. The provider
cancels it if needed, **moves it to the `default` folder** so its own folder
can still be destroyed, drops it from state, and warns `Downtime kept by the
server`. Retention removes it once the SLO window has passed.

**Finished downtimes stay in state.** The server keeps ended and cancelled
downtimes for history, then deletes them after `O2_DOWNTIMES_RETENTION_DAYS`
(90, and never less). A downtime that was `ended`, `cancelled` or
`ended_early` when last read **stays in state after that deletion**, rather
than being created again on the next apply. Otherwise a cancelled maintenance
window would come back. The same holds for a finished downtime deleted by
hand. To schedule it again, replace it (`terraform apply -replace=...`). A
downtime cancelled in the UI is likewise not rescheduled by an update; an
update to one whose record retention has deleted fails with `Downtime not
found` and the same advice.

**Updates.** The provider re-reads the downtime just before writing and sends
that version, so an edit made in the UI after the plan is overwritten without
an error. Only an edit landing between that read and the write fails, with
`Someone changed this downtime since you loaded it. Reload and try again.`;
apply again.
Quick mutes created from an alert's page carry `alert_groups` and
`end_on_clear`, which have no attribute; the provider sends back what the
server holds.

**Started downtimes on later releases.** OpenObserve releases after v1.2.0
let a downtime that has started change only its end, and answer 409 `already
started` otherwise. The provider (1.8.0+) reports `it already started` and
advises replacing the resource rather than editing it. v1.2.0 allows the
edit.

**Per-organization cap.** At most `O2_DOWNTIMES_MAX_PER_ORG` (500) active or
upcoming downtimes: `This organization already has 500 active or upcoming
downtimes, the most allowed.` Ended and cancelled ones do not count.

---

## 7. Import

```bash
terraform import openobserve_downtime.db_upgrade default/3LidhdqdOAv068f3A3B8XUOAX9w
terraform import openobserve_downtime.db_upgrade 3LidhdqdOAv068f3A3B8XUOAX9w   # provider's org
```

The ID is in the downtime's URL in the UI, or in `GET
/api/v2/{org_id}/downtimes`. Both examples in `examples/downtimes/` import and
plan clean with no reconciling apply. There is no data source.
