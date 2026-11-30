<!-- Fragment for references/import-and-drift.md, area: alerting. Merge each
block into the named section. -->

## 1. Every resource supports import (add lines)

```bash
terraform import openobserve_alert.example             default/my_folder_id/2fXkZ8QlmNbYcV1pR3sT
terraform import openobserve_anomaly_alert.example     default/3LhlQwAIzEk7kGxqLOHIBgNiQtx
terraform import openobserve_downtime.example          default/3LidhdqdOAv068f3A3B8XUOAX9w
terraform import openobserve_downtime.example          3LidhdqdOAv068f3A3B8XUOAX9w
```

An alert also imports as `{org_id}/{folder_id}/{alert_id}` (provider 1.5.0+);
the folder is only where the lookup starts, and the folder the server reports
wins. A downtime takes a bare `{downtime_id}` for the provider's organization.
Anomaly alerts and downtimes use KSUIDs like alerts. Neither has a data
source: take the ID from the object's URL in the UI, or from
`GET /api/{org_id}/anomaly_detection` and `GET /api/v2/{org_id}/downtimes`.

## 3. Expect one diff on the first plan after import (add)

Two alerting imports need no reconciling apply at all: a downtime (the
configured `condition` is compared by meaning, and timestamps by instant) and
an alert whose configuration matches the server. Both were verified as import
then a clean plan.

## 4. Adopting rather than recreating (add a paragraph after the table)

**Settings the configuration leaves unset are kept, not reset.**
`openobserve_alert` reads the server just before each update and sends back
what it holds for `notify_on_recovery`, `recovery_destinations`,
`keep_firing_for`, `suppress_repeats`, `runbook_url`, `oncall_team`,
`destinations`, `trigger_condition.operator`, `trigger_condition.threshold`,
`aggregation.group_by` and `query_condition.promql_rule_mode` (kept when unset
since provider 1.5.0; the recovery, runbook, on-call and rule-mode settings
other than `notify_on_recovery` became settable in 1.6.0). So a value set in the UI survives an
unrelated change and never shows as drift while unset. Set the attribute to
take ownership; a change made elsewhere then shows in the plan. Removing it
from the configuration releases it without changing the server. `runbook_url
= ""` and `oncall_team = ""` are how to clear those two. Destination
`metadata` works the same way, and `{}` clears it.

`openobserve_anomaly_alert` does the opposite for its nullable settings
(`band_width`, `alert_budget_per_day`, `alert_window_recover_pct`, `priority`,
`detection_function_field`): removing one sends `null` and clears it.

## 5. How the provider decides what counts as drift (add)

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

**Finished downtimes (downtimes).** A downtime that was `ended`, `cancelled`
or `ended_early` when last read stays in state after the server's retention
deletes it, so a cancelled window is not recreated. Replace it to schedule it
again.

## 6. Server-managed fields (add)

`status` on downtimes, and `duration_secs` on a one-time downtime's
`schedule` (the server sets it to the span). On anomaly alerts: `anomaly_id`,
`band_grouping`, `band_k`, `training_data_start_us`, `training_data_end_us`,
`is_trained`, `status`.

## 7. A plan that will not settle (add an item)

6. **A setting an older server drops.** A server older than an alert setting
   accepts the request and ignores the field. The provider reports `The server
   did not keep this setting` with the version it needs (a warning on create,
   an error on update) instead of an inconsistent result, and the next plan
   keeps showing the change. Upgrade the server or remove the attribute.

## 8. The verification lifecycle (add)

Step 5 for downtimes: destroying a downtime that has already corrected SLO
slices does not delete it. The provider cancels it, moves it to the `default`
folder, drops it from state with a warning, and the server's retention removes
it later. Keep test downtimes' `slos` targets in the future if you need a
clean teardown.
