<!--
Entries for references/import-and-drift.md, area "platform". Each subsection
names the section of the target file it belongs in.
-->

## For section 1, "Every resource supports import"

```bash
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

Every one of these except the singletons also accepts the ID without the
leading `{org_id}/`, meaning the provider's organization. A cipher key name
containing `/` needs the prefix, since the first `/` separates the org.

## For section 2, "Finding identifiers"

| Resource | Where to find the ID |
|---|---|
| Status page | `GET /api/{org}/status_pages` |
| Status page domain | `GET /api/{org}/status_pages/{status_page_id}/domains` |
| Report (a KSUID) | `GET /api/v2/{org}/reports` |
| Saved view | `GET /api/{org}/savedviews` |
| Regex pattern | `GET /api/{org}/re_patterns` |
| Fleet | `GET /api/{org}/fleet/fleets` |
| Enrollment token | `GET /api/{org}/fleet/tokens` |

A stream pattern association has no ID of its own: it is
`{stream_type}/{stream_name}/{field}/{pattern_id}`. Cipher keys and fleet
configurations are addressed by name (`config_id` is the name). The singletons
are imported by organization, and the password policy only as `_meta`; any
other ID is refused.

## For section 3, "Expect one diff on the first plan after import"

Merge note: that section says "Applying converges and recreates nothing" and
that this "was verified for every resource type". Two resources below plan a
**replacement** when the configuration differs from the server
(`openobserve_fleet_config.description`, `openobserve_regex_pattern.name` and
`description`), so qualify it: "for every resource whose configuration matches
what was imported".

Some resources cannot import a secret, so their first apply after an import
sends the configured value again. Verified against Enterprise v1.2.0 for `openobserve_cipher_key`:
one in-place update of `store.local`, then a clean plan.

| Resource | Not imported | First plan after import |
|---|---|---|
| `openobserve_cipher_key` | `store.local`, Akeyless `access_id`, `access_key`, LDAP credentials | In-place update adding them |
| `openobserve_status_page` | `password` (only a hash is stored); the import warns `Status page password not imported` | In-place update setting it |
| `openobserve_status_page_domain` | `txt_value` once the domain is verified | None; it stays null |
| `openobserve_fleet_token` | `token`, unless the provider's user may change the token's fleet | None; it stays null |

And some resources plan a change, or a replacement, unless the configuration is
written to match what the server stores:

- **`openobserve_report`**: `start` is read back in UTC. The same instant
  written with an offset plans an update, and **every update reschedules the
  report**, sending it at once when `start` is in the past. Dashboards are read
  in the server's order; write the `dashboard` blocks in that order.
- **`openobserve_fleet_config`**: set `description` to the server's value before
  planning. A different one **replaces** the configuration, which deletes its
  published versions (and fails while a fleet uses it). `message` is read from
  the latest version.
- **`openobserve_regex_pattern`**: `name` and `description` both replace.
- **`openobserve_saved_view`**: copy `data` from state rather than writing it;
  its layout is the UI's.
- **`openobserve_password_policy`** and **`openobserve_alert_calibration_config`**:
  every attribute left out of the configuration is set to the server default, so
  after importing, write every value you want to keep.
- **`openobserve_org_settings`**: the opposite. Only configured attributes are
  managed, so an import plans nothing for the ones you leave out.

## For section 4, "Adopting rather than recreating"

| Resource | Adoption behaviour |
|---|---|
| `openobserve_org_settings` | Adopts the organization's settings; writes only configured attributes |
| `openobserve_password_policy` | Adopts the instance policy and **overwrites all of it** |
| `openobserve_alert_calibration_config` | Adopts the org's config and overwrites it |
| `openobserve_fleet_settings` | Adopts the org's fleet settings and overwrites them |
| `openobserve_stream_pattern_association` | **Does not adopt**: an existing association fails with `Pattern association already exists` and the import ID |

None of the singletons can be deleted. Destroy drops them from state and leaves
the server as it is, except the last three with `reset_on_destroy = true`, which
write the server defaults. `reset_on_destroy` is read from state, so apply a
change to it before destroying.

## For section 5, "How the provider decides what counts as drift"

**JSON equality** also applies to `openobserve_saved_view.data`: the server's
formatting and key order are not drift.

**Name matching** keeps a status page component's `id` (and its uptime history)
across a reorder: planned components are paired with existing ones by `name`.
Renaming a component is a new component.

**Case-insensitive email matching**: `openobserve_user`,
`openobserve_service_account` and the `users` of roles and groups (1.7.0+), and
`openobserve_oncall_team_member` (1.8.0), keep the configured spelling when the
server holds the same email in lowercase. On a user or service account `email`
is still `RequiresReplace`, so editing only its case plans a replacement; an
on-call team member does not.

**Read-back with retry**: `openobserve_stream` (1.4.2+), `openobserve_user`
(1.7.1+, up to 15 seconds), `openobserve_org_settings`, and
`openobserve_stream_pattern_association` (up to 30 seconds on a cluster) re-read
after a write until the server's caches show the planned values, rather than
recording a stale read.

**Unset keeps the server's value**: folder `icon` (1.7.0+) and
`openobserve_status_page.confirm_after_secs` (which the server cannot unset)
keep whatever the server has while they are not configured.

**Not read back at all**, so changes made outside Terraform are invisible:
cipher key secrets, the status page password (except whether one is set), and a
user's `custom_roles`.

## For section 7, "A plan that will not settle"

- **A singleton declared twice.** `openobserve_org_settings`,
  `openobserve_fleet_settings`, `openobserve_alert_calibration_config` (each per
  organization) and `openobserve_password_policy` (per instance) each describe
  one server object. Two declarations overwrite each other on every apply.
- **A fleet configuration read by a user without write access.** The server
  masks credentials in the YAML, so `yaml` differs on every plan.
- **A stream written by two resources at once.** `openobserve_stream` and
  `openobserve_stream_pattern_association` both write the stream's settings;
  interpolate `stream_name` so they are ordered.
