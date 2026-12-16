# Server errors, decoded

Server messages here were produced by a live OpenObserve server or checked in
the OpenObserve v1.2.0 source. Some rows quote instead the summary of the
diagnostic the provider adds when it recognises a server refusal, and the
"Provider-side errors" and "Provider diagnostics at apply, refresh or destroy"
sections list messages that come from the provider alone. Match on the
distinctive fragment; the surrounding text varies by version.

## Streams

| Message | Cause | Fix |
|---|---|---|
| `stream already exists` | Creating a stream that ingestion already created | None. The provider adopts it |
| `stream [x] is being deleted` | Retried destroy; deletion is asynchronous | None. Treated as success |
| `partition key [x] cannot also be a secondary index field` | Field in both lists | Keep `partition_keys` and `index_fields` disjoint |
| `Stream <name> not found` (404) | Creating an alert on a stream that does not exist | Declare the stream, or wait for ingestion to create it |
| `stream not found` (404) on a DELETE for a stream that exists | The delete endpoint does not normalize the name, unlike every other stream endpoint | Delete by the stored name, which is `effective_name`. The provider resolves this for you |

## Dashboards

| Message | Cause | Fix |
|---|---|---|
| `data did not match any variant of untagged enum PanelFilter` | Panel `filter` shaped as a list | Use `{filterType="group", logicalOperator="AND", conditions=[]}` |
| A second dashboard appears instead of an update | `dashboardId` missing from the body | The provider injects it; only affects raw API calls |

## Alerts

| Message | Cause | Fix |
|---|---|---|
| `Alert destination or workflows is required` | Alert with neither | Add a destination |
| `warning_threshold is not supported on aggregation alerts` | Warning set on the count gate | Use `aggregation.warning_value` |
| `aggregation threshold (having.value) is not numeric` | String `having.value` | An aggregation aggregates numbers; use a numeric threshold |
| `unknown variant ''` | Empty enum string serialized | Send a valid variant, for example `operator = "="` |
| `{"code":400,"message":"4 /10 * * * *\n ^\n"}` | A five-field cron. The server rewrote the leading `*` to the current second | Cron takes SIX fields, seconds first: `0 */10 * * * *` |
| A folder change silently does nothing | `update_alert` passes `None` for the folder | The provider issues a separate move; only affects raw API calls |
| `Group by column <col> not found on stream <stream>` (400), or `Aggregation column <col> not found on stream <stream>` | A `custom` aggregation's `group_by` or `having.column` names a column the stream's schema does not have yet. v1.2.0 checks at save, and a stream declared in Terraform has only `_timestamp` until data arrives | Ingest one record carrying the column, then apply again |
| `cannot be combined with a group-count threshold` | A multi-alert (aggregation or PromQL) with a count gate other than `>= 1` or `> 0` | Leave `operator`/`threshold` at `>= 1` |
| `needs an ordered comparison (>, >=, <, <=)` | A multi-alert whose `having` or `promql_condition` uses `=`, `!=` or a word operator | Use an ordered operator |
| `cannot yet be combined with incident creation` | `creates_incident = true` on a multi-alert | Turn one of them off |
| `cannot be combined with multi-window comparison` | `multi_time_range` on a multi-alert | Remove the comparison windows |
| `per-series alerting needs a PromQL condition` | `promql_multi_alert = true` without `promql_condition`, outside rule mode | Add `promql_condition`, or use rule mode |
| `Failed to parse V1 conditions: ... untagged enum ConditionList` (422) with a `filterType` document | The UI's group shape sent bare | Wrap it: `{ version = 2, conditions = { filterType = "group", ... } }` |
| `recovery destinations were set without notify_on_recovery` | `recovery_destinations` with recovery off (raw API; the provider catches it during `plan`) | Set `notify_on_recovery = true` |
| `recovery destination '<d>' is <Platform>, which recovers by closing the ticket its own firing opened` | A PagerDuty, Opsgenie or ServiceNow destination in `recovery_destinations` but in neither `destinations` nor `warning_destinations` | Put it in one of those; it already receives the recovery there |
| `has no PagerDuty integration key, and a resolve sent without one is discarded` | Recovery on, and a PagerDuty destination without its key. Fails every save, including updates that did not touch it | Add the key, or `notify_on_recovery = false` |
| `That needs the firing payload to be a JSON object, and template '<t>' does not render one` | Recovery on, and a platform destination whose template is not a JSON object | Fix the template |
| `Realtime alerts cannot notify on recovery or keep firing` / `cannot suppress repeat notifications` | Recovery settings on a real-time alert (raw API; the provider catches it during `plan`) | Remove them, or drop `is_real_time` |
| `PromQL rule mode cannot have Critical/Warning value thresholds or a series-count gate` | Rule mode with a comparison (raw API; the provider catches it during `plan`) | Put the comparison in `promql` |

## SLOs

| Message | Cause | Fix |
|---|---|---|
| `window 86400s is not one of the supported rolling windows (7d, 30d, 90d)` | Arbitrary SLO window | Use 604800, 2592000 or 7776000 |
| `missing field 'source'` | Count SLI config without the `source` wrapper | Nest `{mode, query}` under `source` |
| `good_query has an invalid projection: histogram() needs a quoted interval literal` | `histogram(_timestamp)` in an SLO dual query | Write `histogram(_timestamp, '5 minute')` |

## SLO alerts

| Message | Cause | Fix |
|---|---|---|
| `SLO alerts have no count gate` | `trigger_condition.threshold` or `operator` set | Omit both entirely |
| `burn-rate alerts require both a long and a short window` | Only one window given | Set both explicitly |
| `short window 300s must be at least 600s (2 slices)` | Short window under two slice intervals | Raise it. The minimum depends on the SLO's `slice_interval_secs` |
| `per-group alerting (multi_alert) is not yet supported for SLO alerts` | `slo_condition.multi_alert = true` | Alert on the rollup. Works today on aggregation and PromQL |

## Composite alerts

These arrive as machine-readable `code` values in the JSON body. The provider
appends an explanation to each.

| Code | Cause | Fix |
|---|---|---|
| `composite_unsupported_field` | A scheduling or query field sent on a composite | Remove it. Only `silence` is accepted |
| `composite_invalid_expression` | Syntax, operand count, or a duplicate operand | The provider catches these during `plan` |
| `child_not_eligible` | A real-time alert used as a composite child | Real-time alerts have no scheduled state to read |
| `child_referenced` (409) | Deleting an alert a composite still names | Destroy the composite first. Interpolate `alert_id` so Terraform orders it |
| `composite_cycle` (409) | Composite references form a loop | References must form a tree |
| `composite_too_deep` (409) | A composite of a composite of a composite | Nesting is capped at depth 2 |
| `composite_folder_not_found` | Folder does not exist | Composites do not create folders on demand |
| `composite_graph_lock_unavailable` | Concurrent composite writes in one organization | Apply with `-parallelism=1` |
| `composite_writes_disabled` | `ZO_ALERT_COMPOSITE_WRITES_ENABLED=false` | Re-enable it. It is on by default |
| `composite_super_cluster_unsupported` | Composites on a super-cluster deployment | Not available there |
| `child_is_composite` (400) | A composite named as a child, on OpenObserve releases after v1.2.0 (v1.2.0 allows one level) | Name the other composite's children directly |

## Anomaly alerts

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

## Downtimes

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

## Pipelines, functions and destinations

| Message | Cause | Fix |
|---|---|---|
| `Function already exist` (400) | Creating a function whose name is taken | The create endpoint refuses to overwrite. The provider adopts by updating; a raw call needs PUT |
| `has N pipeline dependencies` (409) | Deleting a function a pipeline uses | Destroy the pipeline first. Reference `openobserve_function.<x>.name` so Terraform orders it |
| `'<name>' is used by 1 pipeline (<pipeline>)` (409; older releases: `Destination is currently used by pipeline`) | Deleting a destination a pipeline sends to | Destroy the pipeline first, or remove its remote_stream node |
| `A realtime pipeline with same source stream already exists` | Two realtime pipelines on one stream | A stream can source only one. Extend the existing pipeline |
| `Destination URL blocked by SSRF guard` | The destination host does not resolve | The endpoint is resolved when saved, so it has to exist by apply time |
| `there must be more than 1 node and at least 1 edge` | A graph with nothing in it | A pipeline needs a source and somewhere for records to go |
| `Edge #N's source node not found in nodes list` | An edge names an undeclared node | Edge endpoints are node ids, not names. The provider catches this during `plan` |
| `Failed to parse v1 conditions: data did not match any variant of untagged enum ConditionList` | A condition node using the v2 group shape | Use the v1 tree: `{"and": [{column, operator, value, ignore_case}]}` |
| `ConditionNode must have non-empty conditions` | An empty condition set | A condition node that filters nothing is rejected |
| A JS function is stored as VRL and fails to compile | `trans_type` sent instead of `transType` | The function wire format is camelCase, and the snake_case spelling is silently ignored |

## IAM

| Message | Cause | Fix |
|---|---|---|
| `Not Supported` (403) | Enterprise endpoint on open source | Enable Enterprise with `ZO_OPENFGA_ENABLED=true` |
| `User is already part of the organization` (409) | User already a member | None. The provider adopts |
| A role or group name comes back changed | Server rewrites `[^a-zA-Z0-9_]` to `_` | The provider blocks these during `plan`. Use underscores |
| A group is invisible in the UI | Created through the raw API **with** members, so the org link was never written | Import and apply; the provider creates empty then populates |
| `User does not show the values written` | After 15 seconds of retries, a node still serves the previous `role`, `first_name` or `last_name` from its cache (1.7.1+) | The change was accepted; apply again |
| `Same email listed twice` | Two `users` entries on a role or group that differ only by case | List the email once |
| A role or group plans a change to a member's email after upgrading to 1.7.0 | The server holds a mixed-case membership an earlier release granted, which never reached the account | Apply: it grants the lowercase form and revokes the other |

## On-call

| Message | Cause | Fix |
|---|---|---|
| A bare `404` on every `/oncall/` path | On-call is off: the routes are only mounted on Enterprise v1.2.0+ with `O2_ONCALL_ENABLED` (on by default). Open source answers the same | Enable it, or use an Enterprise server. The provider's diagnostic contains `requires OpenObserve Enterprise v1.2.0` (the exact title varies by resource) |
| `` `x` is not a user of this organization; add them to the org before putting them on call `` | A team member who is not a user of the org | Create the `openobserve_user` first and reference its `email` |
| `only members of this team can be on its rotations, and these people are not: ...; add them to the team first` | A `shift_rule.members` entry not on the team | Build `members` from `openobserve_oncall_team_member` resources so the membership is created first |
| `this team's escalation policy pages X, and the schedule being saved has no such rotation, so those rungs would page nobody; keep the rotation, or edit the policy first` | Removing or renaming a rotation the policy still pages. Terraform updates the schedule before the policy that references it. Also seen after a member was removed outside Terraform and the server dropped their emptied rotation | Two applies: drop it from the policy, then from the schedule |
| `` `x` is covering `rot` (cover `id`), and the schedule being saved has no such rotation ... delete the cover first `` | A current or upcoming override covers the rotation being dropped | Delete the override in the UI, or keep the rotation |
| `this escalation policy would page nobody at some of its levels: ...` | A `user_emails` entry not on the team, or a `destinations` entry that does not exist, is not an alert destination, or is Slack app or Jira | Reference member and destination resources |
| `Slack app destinations cannot receive on-call pages; use the team channel` | A Slack app destination on a policy or team channel | Use a webhook destination |
| `409` on a policy that pages on `slack` | The cluster's nodes run different versions | Retry once every node is upgraded |
| `` a team named `x` already exists `` (409) | Team names are unique per org, on create and on rename | Choose another name, or import the existing team |
| `` `x` is not a known IANA timezone `` | A team or schedule timezone the server cannot resolve | Use an IANA name such as `Europe/Berlin` |
| `` `x` is this organization's default on-call team, so deleting it would leave everything that does not route with nowhere to go; nominate a different default team first, or clear the setting `` (409) | Deleting or replacing the default team | Reference the team from `openobserve_oncall_routing_config` so Terraform clears it first; for a replace, nominate another team first |
| `x is the on-call team of N alerts (a, b); point them at another team first` (409) | Deleting or replacing a team that alerts name in `oncall_team`. Removing the attribute from an alert does not clear it | Set `oncall_team = ""` (or another team) on alerts you keep; reference the team's `id` so destroyed alerts go first |
| `` oncall_team `x` is not an on-call team in this organization `` | An alert's `oncall_team` names a team that does not exist here | Reference `openobserve_oncall_team.x.id`; `""` clears it |
| `x already owns this path` / `This team already owns this path` (409) | Another ownership rule already claims the exact same dimensions | One rule per path per org. Wildcards are compared as written |
| `` `x` is not a correlation field group in this org `` | An ownership dimension name that is not a field group. `service` is always accepted | Use a field group id the org has |

## Incident integrations

| Message | Cause | Fix |
|---|---|---|
| `Not Supported` (403) | Open source | Needs Enterprise v1.2.0+ |
| `External alert sources not enabled` (403) | Enterprise with `O2_INCIDENTS_ENABLED` off (the default) | Set `O2_INCIDENTS_ENABLED=true`. A refresh only warns and keeps state |
| `... already exists in org` (400) | Creating with a taken name | Names are unique per org; import the existing one |
| `500` with `UNIQUE constraint failed` / `Duplicate entry` | Renaming onto a taken name through the raw API | The provider checks before the PATCH and names the conflicting integration |

## Status pages and reports

| Message | Cause | Fix |
|---|---|---|
| `Status pages are not available on this server` | A bare 404 from the status page routes: the server is older than v1.2.0 or runs with `ZO_SYNTHETICS_ENABLED=false` | Status pages are part of synthetics; enable it |
| `validation: locations: at least one location is required` | A synthetic check, typically one feeding a status page, with an empty `locations` list | Register a probe location; read `openobserve_synthetic_locations` |
| `Error ... status page: check not readable` (403 `read access to check`, Enterprise) | A `check_ids` entry is not a check the provider's user can read, or does not exist | Use `openobserve_synthetic.x.synthetic_id` from the same organization |
| `validation: check {id} is not in this org` (400, open source) | A `check_ids` entry that is not a check of this organization | Same |
| `Status page not found` / `Report not found` on update | Deleted outside Terraform between refresh and apply | Apply again; the refresh drops it and it is created anew |
| `Missing password` | `visibility = "password"` without `password` | Set `password`, or use `public` |
| `Status page logo_img was not saved` / `favicon_img` | Open source accepts the image and drops it | Enterprise only; remove the attribute |
| `Status page logo_img was not cleared` | Clearing an image on open source | Only Enterprise changes page images |
| `Status page custom domains require OpenObserve Enterprise` | `openobserve_status_page_domain` on open source (403 `require an enterprise license`) | Enterprise only |
| `confirm_after_secs` stays set after removing it | The server cannot unset it | Not an error. Set `2147483647` to disable it in practice |
| `The report will run right away` (plan warning) | `start` is in the past, and every save of a non-cron report sets its next run to `start` | Use a future `start`, or accept one send per changing apply |
| `Chrome not enabled` | `ZO_REPORT_SERVER_URL` is empty, so the server renders itself, and has no headless Chrome | `ZO_CHROME_ENABLED=true` and `ZO_CHROME_PATH`, or point `ZO_REPORT_SERVER_URL` at a report server |
| `Report username and password ENVs not set` | Same, without the report user | `ZO_REPORT_USER_NAME` and `ZO_REPORT_USER_PASSWORD` |
| `SMTP configuration not enabled` | Same, with `emails` set and no SMTP | `ZO_SMTP_ENABLED=true` and the `ZO_SMTP_*` settings, or drop `emails` for a cache-only report |
| `Report folder not found` | `folder_id` is not a `reports` folder of this org; on import, the user cannot list reports | Use a folder with `folder_type = "reports"`, or `default` |
| `Dashboard not found` | A `dashboard` block's `folder_id` is not the dashboard's folder | Use the dashboard's own `folder_id` |
| `Some dashboards/tabs not found` | The first `tabs` entry is not a `tabId` of that dashboard | Use a `tabId` from the dashboard JSON (`default` for a new dashboard's first tab) |
| `Report already exists` / `Report name already used` | Names are unique per folder; the server checks on create, the provider on rename and move | Choose another name, or import the existing report |
| `Error finding the created report` | The create returns no ID and the folder list does not show the report (Enterprise list permissions) | The report exists: delete it in the UI, or grant list access and import it |
| `Invalid cron` | Five fields, a seconds field starting with `*`, or surrounding whitespace | Six or seven fields, seconds first and fixed: `0 0 9 * * MON` |
| `interval does not apply` / `cron applies to cron frequencies only` | `interval` on `once` or `cron`; `cron` on another type | Remove the attribute that does not belong |
| `A PDF cannot be inline` | `email_attachment_type = "inline"` with a PDF | Use `png` or `csv`, or attach |
| `already exists in this organization` (saved view) | A view of the same type with the same name, ignoring ASCII case | Choose another name, or import the view |

## Sensitive data redaction and cipher keys

| Message | Cause | Fix |
|---|---|---|
| `Regex patterns require OpenObserve Enterprise` / `Cipher keys require OpenObserve Enterprise` | Open source, or for patterns a build without `vectorscan` (403 `not supported`, or a 404 without the routes) | Enterprise only |
| `Regex pattern not found` (association) | `pattern_id` names a pattern the server does not know | Set it from `openobserve_regex_pattern.x.pattern_id` |
| `Error in creating block db for given pattern : check if given pattern is correct` | The pattern is not valid Hyperscan: backreferences and lookaround are the usual cause | Rewrite without them. The plan does not check the dialect |
| `Cannot delete pattern, associated with ["org/logs/stream:field"]` | Deleting, or replacing, a pattern that a stream field still uses | Remove the associations first. Interpolating `pattern_id` makes Terraform do it |
| `Regex pattern already exists` | A pattern with that name exists | Rename, or import it |
| `the server's pattern registry does not know pattern ... although it is stored` | The in-memory registry lagged the database past the provider's wait | Apply again in a moment |
| `Pattern association already exists` | The (stream, field, pattern) is already associated, for example in the UI. Not adopted on purpose | Import it with the ID the message prints |
| `the Detect policy requires ZO_SDR_DETECT_POLICY_ENABLED=true on this node` (provider summary: `The Detect policy is disabled on this server`) | `policy = "Detect"` sent to a node without the flag. It gates authoring only, per node | Enable it on every node that answers the API, or use another policy |
| `Stream not found` (association) | The stream does not exist yet | Create it with `openobserve_stream` and set `stream_name` from it |
| `Pattern association not kept by the server` | Accepted but not reported: open source ignores associations; on a cluster, a lagging node | Enterprise only; on a cluster, the next apply reports it as existing and gives the import ID |
| `Pattern association does not read back as planned` | A cluster node still reports the old `policy` or `apply_at` after 30s. A warning on create, an error on update | Apply again once the cluster has caught up |
| `Invalid aes-256-siv key` | `store.local` is not 64 bytes of standard base64, or contains a line break | `openssl rand -base64 64 \| tr -d '\n'`, or `random_bytes` with `length = 64` and its `base64` |
| `Missing store.local` / `Unexpected store.akeyless` (and the other variants) | A `type` without its matching sibling, or with another variant's | Set exactly the sibling the `type` names |
| `Error creating cipher key` (400) | The server's test encryption failed: material that does not suit the mechanism, or an unreachable Akeyless store | Check the material and that `base_url` is reachable from the server |
| `Cipher key already exists` | A key with that name exists | Rename, or import it |

## Fleet

| Message | Cause | Fix |
|---|---|---|
| `Fleet management requires OpenObserve Enterprise v1.2.0 or later` | Open source, or an older release | Enterprise v1.2.0+ |
| `Fleet management is disabled on this server` (503) | `O2_FLEET_ENABLED=false` | Enable it; it is on by default |
| `Fleet is still in use` (409) | The fleet holds collectors or unrevoked enrollment tokens | Destroy its tokens, and remove or move its collectors in the Fleet UI |
| `The default fleet cannot be imported` | Importing the built-in `default` fleet | It is not manageable; tokens default to it |
| `Fleet name already exists` | Creating or renaming onto a taken name | Choose another name |
| `Fleet configuration is still in use` (409) | Deleting, or replacing, a configuration a fleet runs or is rolling out to, or a collector is assigned | Roll those fleets out to another configuration first |
| `Fleet configuration already exists` (409) | The `config_id` is taken, including by the configuration a `create_before_destroy` replacement replaces | Choose another `config_id`, or import it |
| `Invalid collector configuration` (plan) | The server's validator refused the YAML: no pipelines, an undefined component, a URL provider, or a restricted component | Fix the YAML; the message lists each problem |
| A configuration plans a change to `yaml` on every run | The provider's user lacks write access to `fleet_configs`, so the server masks credentials in what it returns | Grant write access |
| `Replacing an enrollment token needs a new name` (plan) | Changing `fleet_id`, `max_uses` or `expires_in_days` replaces the token, and the revoked one keeps its name | Change `name` too, for example with a version suffix |
| `Enrollment token may need a new name` (plan warning) | The new fleet is not known yet; only deleting the old fleet in the same apply would free the name | Change `name` too |
| `Enrollment token is revoked` | Importing a revoked token | Create a new token with a new name |
| `Duplicate restricted component` | Two entries that differ only by case or `_`, such as `otlp_http` and `otlphttp` | List one |

## Organization and instance settings

| Message | Cause | Fix |
|---|---|---|
| `OpenObserve applied none of the organization settings` (400 `No valid field found`) | Only `claim_parser_function` written, on open source | Enterprise only; remove it |
| `OpenObserve did not keep some organization settings` | A setting accepted and dropped (`claim_parser_function` on open source), or a cluster node that has not seen the write | Remove the attribute, or apply again |
| `The password policy requires OpenObserve Enterprise v1.2.0 or later` | Open source, or an older release | Enterprise v1.2.0+ |
| `Error ... password policy: permission denied` | The provider's user is not root or an admin of `_meta` | Manage the policy as root |
| `The provider's user must reset its password` (403 `password_reset_required`) | The policy flagged the provider's own user, after a tightening or an expiry under `rotation_days` | Sign in as that user and change the password; manage the policy as root, which is never flagged |
| `This change raises the password complexity requirements` (plan warning) | `min_length` up, `max_length` down, or a `require_*` turned on | Expected: every native user except root must reset at next sign-in |
| `Users flagged for a password reset` (apply warning) | The same, reported with the count | Tell the users |
| `max_length below min_length`, `Warning longer than rotation`, `Too little password history kept`, `Lockout starts above its maximum` | Cross-field rules, with an unset attribute standing for its default (warning 7 days, history kept 30, lockout max 3600) | Set the related attribute too |
| `Alert calibration is disabled on this server` (404) | `O2_ALERT_CALIBRATION_ENABLED=false` | Enable it. A refresh only warns and keeps state |
| `Alert calibration requires OpenObserve Enterprise v1.2.0 or later` | Open source, or an older release | Enterprise v1.2.0+ |
| `No RUM token` | The signed-in user has no RUM token in that organization | Read it through a provider alias signed in as a member of the organization |

## Provider-side errors

These come from the provider during `plan`, before any request is made.

| Message fragment | Meaning |
|---|---|
| `Invalid composite expression` | Syntax, fewer than 2 or more than 10 children, or a duplicate operand |
| `a composite needs at least 2 children` | A composite of one is just the child |
| `child ... referenced more than once` | Duplicates are rejected, not deduplicated |
| `Provider produced inconsistent result after apply` | A provider bug. Report it with the resource type and the attribute named |
| `Rule mode needs a PromQL alert` / `Rule mode needs a metrics stream` | `promql_rule_mode` on a non-PromQL alert or a non-metrics stream |
| `Not accepted in rule mode` | `promql_condition`, `promql_warning_value`, `aggregation`, `multi_time_range` or `warning_threshold` alongside rule mode |
| `Rule mode fires on any returned series` | Rule mode with a trigger other than `>= 1` or `> 0` |
| `Rule mode with a pending period is a multi-alert` | Rule mode, a `pending_period_sec`, and no `promql_multi_alert = true` |
| `recovery_destinations needs notify_on_recovery` | Recovery destinations while recovery is off, including unset on a new alert |
| `... does not apply to a real-time alert` | `notify_on_recovery`, `keep_firing_for`, `suppress_repeats`, `recovery_destinations` or `warning_destinations` with `is_real_time = true` |
| `Invalid runbook_url` | Not an `http(s)://` URL with a host, has whitespace, or over 2048 characters. `""` clears it |
| `histogram_interval is off the bucket grid` | An anomaly interval that does not divide 2001-01-01T00:00:00Z, such as `7m` or `5h` |
| `Recover percent above fire percent` | `alert_window_recover_pct` greater than `alert_window_fire_pct` |
| `Window out of range` / `Window longer than the time between repeats` | A one-time window outside 1 minute to 7 days, or a recurring window that would overlap the next |
| `Reminder too early` / `Reminder longer than the window` | `ending_soon_lead_secs` under 60, or longer than the window |
| `Condition has nothing to narrow` | A downtime `condition` where every target is synthetics |
| `Duplicate rotation id` | Two rotations of a schedule share an id, compared ignoring case. The server would say `` two rotations share the id `x` `` |
| `Ambiguous shift rules` | Two rules of one rotation can apply at once and neither outranks the other: same `priority` and same restrictions (even with disjoint `starts_at`/`ends_at`), or same priority, restriction count and `anchor` with windows that can overlap. Give one a higher priority |
| `Invalid shift length` | `shift_length` is not a positive Go duration. Days are not a unit: a week is `168h` |
| `Duplicate shift rule member` / `Shift rule ends before it starts` / `Empty restriction` | A person twice in one rule; `ends_at` not after `starts_at`; a restriction whose start equals its end |
| `Duplicate rung priority` / `Rungs out of order` / `Duplicate step delay` / `Steps out of order` | Rungs must ascend by priority and steps by `after_seconds`, one of each value |
| `Step pages nobody` / `Missing channels` | A step with no target; a rung with steps but no `channels` |
| `Channels need email` | `sms`, `voice` or `slack` without `email`. The server would say `` priority `P1` pages by SMS, voice or Slack, so it must also page by email `` |
| `Invalid dimension value` | An ownership value that is blank, padded, not lowercase, a bare `*`, or uses `*` anywhere but last |
| `Not one of the team's destinations` | `slack_same_room_destination` is not in the channel's `destinations` |
| `Destinations in config` / `Reserved name` | An incident integration with a `destinations` key in `config`, or named `default` |

## Provider diagnostics at apply, refresh or destroy

These come from the provider, but only once it has talked to the server.

| Message fragment | Meaning |
|---|---|
| `Recovery notifications are on for this alert` (apply) | Making an alert real-time while the server has recovery on and the attribute is unset. Write `notify_on_recovery = false` |
| `The server did not keep this setting` | The server is older than an alert setting (`recovery_destinations`, `keep_firing_for`, `runbook_url`, `oncall_team`: v1.1.0; `suppress_repeats`, `promql_rule_mode`: v1.2.0-rc1; `warning_destinations`: v1.3.0-rc1). A warning on create, an error on update |
| `HTTP 429` `rate_limit_exceeded`, `Request limit reached for <org>/<path>` | The organization's API rate limit, per second by default (an administrator can set per minute or per hour, per role or per user). The provider already retried (`max_retries`, default 5). Set `max_requests_per_second` in the provider block (provider 1.11.0+) or run with a lower `-parallelism`. With a per-second limit, waiting between runs does not help: each plan sends the same burst |
| `Alert folder not found` (warning) | The alert is in no folder the credentials can list; `folder_id` keeps its last value |
| `Anomaly alerts require OpenObserve Enterprise` | Open-source server |
| `OpenObserve is too old for openobserve_anomaly_alert` | Server older than v1.1.0; the provider removes what it created |
| `Downtimes require OpenObserve Enterprise v1.2.0-rc1 or later` | Open-source or older server |
| `Downtime kept by the server` (warning) | A downtime that corrected SLO slices was cancelled and left to retention instead of deleted |
| `OpenObserve refused to empty the on-call schedule` | Destroying a schedule saves it empty, and the policy or a cover still names a rotation. Change the policy or delete the cover first, or `terraform state rm` the schedule |

## Streams, tokens, and synthetics

| Message fragment | Meaning |
|---|---|
| `stream [x] is being deleted` | The stream was deleted and its marker has not cleared yet. The data retention job clears it on `ZO_COMPACT_DATA_RETENTION_INTERVAL`, 3600s by default. Nothing to fix; wait, or use a different name. This is why destroy-then-apply cycles fail on streams |
| `Token with name 'x' already exists in this org` | An ingestion token with that name was disabled rather than deleted, and the record still holds the name. Pick a new name; the old one cannot be reused |
| `validation: config: this check needs up to Xm per run, which is over the Ym check budget` | A synthetic check's worst case exceeds `ZO_SYNTHETICS_MAX_CHECK_BUDGET_SECS`. Lower `retries`, shorten `config.journey_budget_ms`, or drop a browser/device combo |
| `config.steps[0]: first step must be 'navigate'` | A browser journey has to start by going somewhere |
| `config.steps[n]: missing field 'id'` | Every journey step needs a stable unique `id` |
| `config.steps[n]: 'assert' step requires an 'assertion'` | Kinds: `element_visible`, `element_not_visible`, `element_text`, `url_matches`, `page_title`, `element_attribute` |
| `config.steps[n]: 'fill' step requires a 'value'` | `fill` and `select` both need one |
| `FOREIGN KEY constraint failed` / SQLite `787` on a synthetic **create** | The folder is the wrong type. A check needs `folder_type = "synthetics"`; an `alerts` folder fails with this instead of anything naming the folder |
| `FOREIGN KEY constraint failed` / SQLite `787` on a synthetic **update** | The update body must carry `folder_id`. The provider does this; seeing it means a provider bug |
| A bare `404` on every synthetics path | The feature is off. The routes are not registered unless `ZO_SYNTHETICS_ENABLED=true` (the default since v1.2.0-rc1; `false` before), so this is indistinguishable from a missing check by status alone. The provider adds a diagnostic saying so |
| `Stream settings may not reflect the latest write` (warning) | A re-read failed during the post-write wait, so state is from an earlier read. Plan again; anything outstanding shows as a change |
| `The server did not keep the folder icon` | Folder `icon` on a server older than v1.0.0, which drops it silently. A warning on create, an error on update. Upgrade the server, or remove `icon` |

A synthetic check that saves successfully but never runs is usually assigned to
a location whose `status` is `pending`, meaning no agent has checked in. Read
`openobserve_synthetic_locations` and look at `status` and `enabled`.

## Not an API error

**SQLite `code: 517`** is write contention on a local single-node metastore,
seen when Terraform applies many resources in parallel against a dev server. Use
`terraform apply -parallelism=1`.

**`401 Unauthorized` on every request** usually means `OPENOBSERVE_USERNAME` is
set to a username rather than the login email. Authentication is HTTP Basic with
the email address.

## Reading an unfamiliar error

1. If the body has a `"code"` field with a snake_case string, it is a composite
   alert error; see the table above.
2. If it mentions `Failed to deserialize the JSON body into the target type`,
   the shape is wrong rather than the values. For SLOs that is almost always the
   `source` wrapper; for dashboards it is almost always `filter`.
3. If it is a bare 404 naming a stream, the stream does not exist yet.
4. If it is a 403 saying `Not Supported`, the endpoint is Enterprise-only.
5. If it is a bare 404 on every path of a feature (synthetics, status pages,
   on-call), the feature is switched off or the server is too old for it; see
   that feature's section above.
