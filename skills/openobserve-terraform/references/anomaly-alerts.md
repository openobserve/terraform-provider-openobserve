# Anomaly alerts

`openobserve_anomaly_alert` (provider 1.5.0+) is a detector trained on a
stream's history. It flags each bucket whose value leaves the band
`expected ± k·σ` and notifies alert destinations. There is no threshold to
pick, which is the point: it is for series whose normal level moves with the
hour and the weekday.

**Requires OpenObserve Enterprise v1.1.0 or later.** It is not part of the
open-source edition.

It is a separate resource from `openobserve_alert` because OpenObserve stores
it as an anomaly detection config at `/api/{org_id}/anomaly_detection`, not as
a v2 alert. It still lives in an **alert folder** (`folder_type = "alerts"`),
like SLOs and every other kind of alert.

```hcl
resource "openobserve_anomaly_alert" "checkout_volume" {
  folder_id   = openobserve_folder.anomalies.folder_id
  name        = "checkout_volume"
  stream_name = "app_logs"

  filters = [
    { field = "service", operator = "=", value = "checkout" },
  ]
  detection_function       = "count"
  histogram_interval       = "5m"
  schedule_interval        = "15m"
  detection_window_seconds = 3600

  alert_destinations = [openobserve_alert_destination.slack.name]
}
```

---

## 1. The series

One aggregation (`detection_function`) per `histogram_interval` bucket, read
one of two ways:

| Mode | Set | Notes |
|---|---|---|
| filters | `filters` (or neither) | Rows ANDed together. Omit both `filters` and `custom_sql` to aggregate every row |
| custom SQL | `custom_sql` | Must bucket with `histogram(_timestamp, '<histogram_interval>')` and return one numeric value per bucket |

`filters` and `custom_sql` conflict, which is caught during `plan`.

**The filter operators are not the alert operators.** They are snake_case and a
different set: `=`, `!=`, `>`, `<`, `contains`, `not_contains`,
`starts_with`, `ends_with`, `in`, `not_in`, `is_null`, `is_not_null`,
`str_match`, `re_match`, `re_not_match`. `value` is always a string; `in` and
`not_in` take a comma-separated list, and `is_null`/`is_not_null` take `""`.

`detection_function` is `count`, `avg`, `sum`, `min`, `max`, `p50`, `p95` or
`p99`:

| Function | `detection_function_field` |
|---|---|
| `count` | **Must not be set** (`detection_function_field not allowed with count`) |
| everything else | **Required** (`Missing detection_function_field`). With `custom_sql` it names the query's output column, for example `value` |

The server stores the pair as `fn(field)`; the provider splits it back.

### `custom_sql` rules the server enforces

- exactly one `SELECT` (`custom_sql must be exactly one SELECT statement`)
- `histogram()` states its interval explicitly
  (`custom_sql histogram() must state its interval explicitly`)
- no timezone or origin argument to `histogram()`
  (`must not take a timezone or origin argument`)

---

## 2. Intervals: the rules that fail on apply

Intervals are a whole number and a unit: `30s`, `5m`, `1h`, `1d`.

| Rule | Where it is caught | Message fragment |
|---|---|---|
| `histogram_interval` divides the bucketing origin, 2001-01-01T00:00:00Z (978307200 s). `30s`, `1m`, `5m`, `10m`, `15m`, `30m`, `90m`, `1h`, `2h`, `3h`, `4h`, `6h`, `12h`, `1d` qualify; `7m`, `11m`, `5h`, `7h`, `10h`, `2d` do not | `plan` | `histogram_interval is off the bucket grid` |
| `schedule_interval` at least 60 seconds | server | `must be at least 60 seconds` |
| `schedule_interval` not shorter than, and a whole multiple of, `histogram_interval` | server | `must not be shorter than histogram_interval`, then `must be a whole multiple of histogram_interval` |
| `detection_window_seconds` at least `schedule_interval` plus `histogram_interval` | server | `must not be shorter than schedule_interval`, then `detection_window_seconds must be at least schedule_interval plus histogram_interval` |
| `alert_window_buckets` x `histogram_interval` at most 24 hours | server | `must span at most 24h` |

The grid rule exists because an interval that does not divide the origin puts
runs on different grids, so their buckets never line up.

---

## 3. The band

The band is `expected ± k·σ`. Three ways to choose k:

| Set | k |
|---|---|
| neither (Auto) | Training picks it, between 3 and 6, reported as `band_k` |
| `band_width` (1 to 10) | Fixed at that value |
| `alert_budget_per_day` (> 0) | OpenObserve moves k to deliver about that many alerts a day. `band_k` then reports the moved k, which can leave 3 to 6 |

`band_width` and `alert_budget_per_day` conflict (caught during `plan`).
Changing the band or the window settings takes effect on the next detection
run, without retraining.

Training starts as soon as an enabled alert is created, reads at least 21 days
of history (`training_window_days`, default 28), and repeats every
`retrain_interval_days` (default 7; `0` never retrains). What it chose is
exposed read-only: `band_grouping` (`weekend_hour` or `global`; older builds
may report `hour_of_week` or `hour_of_day` until they retrain), `band_k`,
`training_data_start_us`, `training_data_end_us`, `is_trained`, and `status`
(`waiting`, `training`, `ready`, `failed`, `disabled`). **`band_grouping`,
`band_k` and the training span are null right after the first apply** (and
`is_trained` false); a later refresh picks them up. An update keeps all six at
their planned values even if training finished between plan and apply, so it
never reports an inconsistent result.

---

## 4. Delivery

| Attribute | Default | Meaning |
|---|---|---|
| `alert_direction` | `both` | `above`, `below` or `both`. Gates delivery only; detection records both |
| `alert_window_buckets` | 1 | Length of the alert window in buckets |
| `alert_window_fire_pct` | 100 | Percent of the window out of band to fire, > 0 and <= 100 |
| `alert_window_recover_pct` | unset (= fire pct) | Recover below this percent, > 0 and <= fire pct |
| `alert_enabled` | `true` | Deliver to `alert_destinations`. Detection runs either way |
| `enabled` | `true` | Train and run at all. A disabled alert is neither trained nor evaluated |

`alert_window_recover_pct` above `alert_window_fire_pct` is caught during
`plan` (`Recover percent above fire percent`): the alert would recover while
still above the level that fires it.

```hcl
  alert_direction          = "above" # deliver rises only
  alert_window_buckets     = 4       # fire when 3 of the last 4 buckets
  alert_window_fire_pct    = 75      # are out of band, and recover when
  alert_window_recover_pct = 50      # fewer than half of them are
```

---

## 5. Update semantics

- **Removing an optional setting clears it.** `band_width`,
  `alert_budget_per_day`, `alert_window_recover_pct`, `priority` and
  `detection_function_field` are sent as explicit `null` when unset, which the
  server reads as "back to the default". This is the opposite of
  `openobserve_alert`, whose unset recovery settings keep the server's value.
- **An unchanged `schedule_interval` is not sent.** The server resets the
  detection trigger to run immediately whenever the field is present.
- **`stream_name` and `stream_type` force replacement.** `stream_type`
  defaults to `logs`.
- **`folder_id` moves the alert in place**, through the same call the UI uses.
  On v1.2.0 that call also repoints the alert's OpenFGA folder relation. The
  provider's own documentation warns that up to v1.2.0-rc1 it did not, so with
  RBAC on an older server, folder permissions may still follow the old folder;
  recreate the alert there if that matters.
- **Tags must be lowercase and trimmed, and not empty** (`Tags must be
  lowercase and trimmed`, `Empty tag`). The server stores them that way, so
  anything else would read back changed.
- **`detection_function_field` must not have surrounding whitespace**
  (`detection_function_field has surrounding whitespace`), for the same reason.

---

## 6. Errors the provider explains

| Diagnostic summary | Cause |
|---|---|
| `Anomaly alerts require OpenObserve Enterprise` | Open-source server: the routes do not exist and answer 404. The provider tells this apart from a missing alert by reading `build_type` from `/config` |
| `OpenObserve is too old for openobserve_anomaly_alert` | A server older than v1.1.0 has no band settings and drops them. When the organization's existing anomaly alerts already show that, the provider refuses before creating anything; otherwise it deletes what it just created and keeps nothing in state, so the resource is not tainted and recreated into the same failure |
| `Anomaly detection is disabled on this server` | 403 `Anomaly detection is disabled`: the server runs with `O2_ANOMALY_DETECTION_DISABLED=true` |
| `Error ... anomaly alert: unauthorized` | 401. Wrong credentials, **or** the `org_id` does not exist or the user is not a member: OpenObserve answers both the same way |

With RBAC, a deleted config answers `403 Unauthorized Access` rather than 404.
The provider checks the organization's list and treats an ID missing from it
as gone, so a refresh after an out-of-band delete removes it from state.

---

## 7. Import, and what else refers to it

```bash
terraform import openobserve_anomaly_alert.checkout_volume default/3LhlQwAIzEk7kGxqLOHIBgNiQtx
```

The ID is in the alert's URL in the UI, or in `GET
/api/{org_id}/anomaly_detection`. There is no data source.

A downtime mutes anomaly alerts with a `target { module = "anomaly_detections" }`
block; see `downtimes.md`.
