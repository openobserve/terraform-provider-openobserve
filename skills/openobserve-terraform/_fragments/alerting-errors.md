<!-- Fragment for references/errors.md, area: alerting. Merge each block into
the named section; new sections go after "Composite alerts". -->

## Alerts (append rows)

| Message | Cause | Fix |
|---|---|---|
| `Group by column <col> not found on stream <stream>` (400), or `Aggregation column <col> not found on stream <stream>` | A `custom` aggregation's `group_by` or `having.column` names a column the stream's schema does not have yet. v1.2.0 checks at save, and a stream declared in Terraform has only `_timestamp` until data arrives | Ingest one record carrying the column, then apply again |
| `cannot be combined with a group-count threshold` | A multi-alert (aggregation or PromQL) with a count gate other than `>= 1` or `> 0` | Leave `operator`/`threshold` at `>= 1` |
| `needs an ordered comparison (>, >=, <, <=)` | A multi-alert whose `having` or `promql_condition` uses `=`, `!=` or a word operator | Use an ordered operator |
| `cannot yet be combined with incident creation` | `creates_incident = true` on a multi-alert | Turn one of them off |
| `cannot be combined with multi-window comparison` | `multi_time_range` on a multi-alert | Remove the comparison windows |
| `per-series alerting needs a PromQL condition` | `promql_multi_alert = true` without `promql_condition`, outside rule mode | Add `promql_condition`, or use rule mode |
| `Failed to parse V1 conditions: ... untagged enum ConditionList` (422) with a `filterType` document | The UI's group shape sent bare | Wrap it: `{ version = 2, conditions = { filterType = "group", ... } }` |
| `recovery destinations were set without notify_on_recovery` | `recovery_destinations` with recovery off (raw API; the provider catches it during `plan`) | Set `notify_on_recovery = true` |
| `recovery destination '<d>' is <Platform>, which recovers by closing the ticket its own firing opened` | A PagerDuty, Opsgenie or ServiceNow destination in `recovery_destinations` but not in `destinations` | Put it in `destinations`; it already receives the recovery there |
| `has no PagerDuty integration key, and a resolve sent without one is discarded` | Recovery on, and a PagerDuty destination without its key. Fails every save, including updates that did not touch it | Add the key, or `notify_on_recovery = false` |
| `That needs the firing payload to be a JSON object, and template '<t>' does not render one` | Recovery on, and a platform destination whose template is not a JSON object | Fix the template |
| `Realtime alerts cannot notify on recovery or keep firing` / `cannot suppress repeat notifications` | Recovery settings on a real-time alert (raw API; the provider catches it during `plan`) | Remove them, or drop `is_real_time` |
| `PromQL rule mode cannot have Critical/Warning value thresholds or a series-count gate` | Rule mode with a comparison (raw API; the provider catches it during `plan`) | Put the comparison in `promql` |

## Anomaly alerts (new section)

| Message | Cause | Fix |
|---|---|---|
| `must not be shorter than histogram_interval` / `must be a whole multiple of histogram_interval` | `schedule_interval` shorter than, or not a multiple of, `histogram_interval` | For example `histogram_interval = "5m"`, `schedule_interval = "15m"` |
| `must be at least 60 seconds` | `schedule_interval` under a minute | Raise it |
| `must not be shorter than schedule_interval` | `detection_window_seconds` below `schedule_interval` | Raise `detection_window_seconds` |
| `detection_window_seconds must be at least schedule_interval plus histogram_interval` | Look-back too short, so buckets between runs would never be scored | Raise `detection_window_seconds` |
| `must span at most 24h` | `alert_window_buckets` x `histogram_interval` over a day | Fewer buckets or a shorter interval |
| `custom_sql histogram() must state its interval explicitly` | `histogram(_timestamp)` without the interval | Write `histogram(_timestamp, '<histogram_interval>')` |
| `custom_sql must be exactly one SELECT statement` | Several statements, or not a SELECT | One SELECT |
| 403 `Anomaly detection is disabled` | `O2_ANOMALY_DETECTION_DISABLED=true` on the server | Re-enable it |
| 401 on an anomaly call with working credentials | The `org_id` does not exist or the user is not a member; OpenObserve answers that like bad credentials | Check `org_id` |

## Downtimes (new section)

| Message | Cause | Fix |
|---|---|---|
| `This downtime is active or scheduled. Cancel it first.` (409) | Deleting a live downtime through the raw API | None in Terraform. The provider cancels before deleting |
| `This downtime corrected SLO slices. Cancel it instead.` (409) | Deleting a downtime with an `slos` target after one of its windows started | None. The provider cancels it, moves it to `default`, drops it from state and warns; retention removes it later |
| `The end time is in the past. Pick an end time after now.` | A new or changed schedule with no window left ahead | Move the dates forward. A downtime with an `slos` target is exempt |
| `Tags narrow synthetics checks only. Remove the tags from alerts.` | `tags` on an `alerts` target, on v1.2.0 | Narrow by `ids` or `folder_ids`. Later releases accept it |
| `` `<key>` is not a dimension of this organization `` | A `condition` key that is not a semantic field group ID | Use the group ID, for example `environment`, not `env` |
| `Every way to satisfy the condition must include an = pair` | A condition built from `!=` alone | Add an `=` pair to every branch |
| `` `<tz>` is not a known IANA timezone. `` | Bad `schedule.timezone` | Use an IANA name such as `Europe/Berlin` |
| `This schedule never produces a window.` | A recurring schedule whose `ends_at` date leaves no window | Move `ends_at` or `starts_at` |
| `Someone changed this downtime since you loaded it.` (409) | Edited elsewhere between the read and the update | Apply again |
| `This organization already has 500 active or upcoming downtimes` | `O2_DOWNTIMES_MAX_PER_ORG` reached | Remove or let some end |
| 409 `already started` (releases after v1.2.0) | Changing more than the end of a downtime that has started | Replace the resource (`terraform apply -replace=...`) |
| 403 `Downtimes are not enabled` | `O2_DOWNTIMES_ENABLED=false` | Re-enable it |

## Composite alerts (append row)

| Code | Cause | Fix |
|---|---|---|
| `child_is_composite` (400) | A composite named as a child, on OpenObserve releases after v1.2.0 (v1.2.0 allows one level) | Name the other composite's children directly |

## Provider-side errors (append rows; all of these are raised during `plan`)

| Message fragment | Meaning |
|---|---|
| `Rule mode needs a PromQL alert` / `Rule mode needs a metrics stream` | `promql_rule_mode` on a non-PromQL alert or a non-metrics stream |
| `Not accepted in rule mode` | `promql_condition`, `promql_warning_value`, `aggregation`, `multi_time_range` or `warning_threshold` alongside rule mode |
| `Rule mode fires on any returned series` | Rule mode with a trigger other than `>= 1` or `> 0` |
| `Rule mode with a pending period is a multi-alert` | Rule mode, a `pending_period_sec`, and no `promql_multi_alert = true` |
| `recovery_destinations needs notify_on_recovery` | Recovery destinations while recovery is off, including unset on a new alert |
| `... does not apply to a real-time alert` | `notify_on_recovery`, `keep_firing_for`, `suppress_repeats` or `recovery_destinations` with `is_real_time = true` |
| `Invalid runbook_url` | Not an `http(s)://` URL with a host, has whitespace, or over 2048 characters. `""` clears it |
| `histogram_interval is off the bucket grid` | An anomaly interval that does not divide 2001-01-01T00:00:00Z, such as `7m` or `5h` |
| `Recover percent above fire percent` | `alert_window_recover_pct` greater than `alert_window_fire_pct` |
| `Window out of range` / `Window longer than the time between repeats` | A one-time window outside 1 minute to 7 days, or a recurring window that would overlap the next |
| `Reminder too early` / `Reminder longer than the window` | `ending_soon_lead_secs` under 60, or longer than the window |
| `Condition has nothing to narrow` | A downtime `condition` where every target is synthetics |

## Provider diagnostics at apply, refresh or destroy (new section after "Provider-side errors")

These come from the provider, but only once it has talked to the server.

| Message fragment | Meaning |
|---|---|
| `Recovery notifications are on for this alert` (apply) | Making an alert real-time while the server has recovery on and the attribute is unset. Write `notify_on_recovery = false` |
| `The server did not keep this setting` | The server is older than an alert setting (`recovery_destinations`, `keep_firing_for`, `runbook_url`, `oncall_team`: v1.1.0; `suppress_repeats`, `promql_rule_mode`: v1.2.0-rc1). A warning on create, an error on update |
| `Alert folder not found` (warning) | The alert is in no folder the credentials can list; `folder_id` keeps its last value |
| `Anomaly alerts require OpenObserve Enterprise` | Open-source server |
| `OpenObserve is too old for openobserve_anomaly_alert` | Server older than v1.1.0; the provider removes what it created |
| `Downtimes require OpenObserve Enterprise v1.2.0-rc1 or later` | Open-source or older server |
| `Downtime kept by the server` (warning) | A downtime that corrected SLO slices was cancelled and left to retention instead of deleted |
