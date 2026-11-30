<!--
Entries for references/errors.md, area "platform": status pages, reports,
saved views, sensitive data redaction, cipher keys, fleet, organization and
instance settings, plus the 1.4.2 to 1.7.1 IAM, stream and folder changes.

Merge note: errors.md opens with "Every message here was produced by a live
OpenObserve server". These tables mix server messages (checked in the
OpenObserve v1.2.0 source or produced by a live run) with provider diagnostic
summaries (quoted from the provider code). Either qualify that sentence, for
example "Server messages were produced by a live OpenObserve server; quoted
diagnostic summaries come from the provider", or move the provider-only rows to
the "Provider-side errors" section. The last two sections below are rows for
the EXISTING "IAM" and "Streams, tokens, and synthetics" tables, not new
sections.
-->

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

## Rows for the existing "IAM" table

| Message | Cause | Fix |
|---|---|---|
| `User does not show the values written` | After 15 seconds of retries, a node still serves the previous `role`, `first_name` or `last_name` from its cache (1.7.1+) | The change was accepted; apply again |
| `Same email listed twice` | Two `users` entries on a role or group that differ only by case | List the email once |
| A role or group plans a change to a member's email after upgrading to 1.7.0 | The server holds a mixed-case membership an earlier release granted, which never reached the account | Apply: it grants the lowercase form and revokes the other |

## Rows for the existing "Streams, tokens, and synthetics" table

That table has two columns; the cause and fix are joined here to match.

| Message fragment | Meaning |
|---|---|
| `Stream settings may not reflect the latest write` (warning) | A re-read failed during the post-write wait, so state is from an earlier read. Plan again; anything outstanding shows as a change |
| `The server did not keep the folder icon` | Folder `icon` on a server older than v1.0.0, which drops it silently. A warning on create, an error on update. Upgrade the server, or remove `icon` |
