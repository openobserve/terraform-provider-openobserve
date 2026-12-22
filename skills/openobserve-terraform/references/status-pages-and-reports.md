# Status pages, reports and saved views

| Resource | Edition | Needs |
|---|---|---|
| `openobserve_status_page` | Both, v1.1.0+ | `ZO_SYNTHETICS_ENABLED=true` (the default since v1.2.0-rc1). `logo_img` and `favicon_img` need Enterprise |
| `openobserve_status_page_domain` | Enterprise v1.1.0+ | Synthetics enabled |
| `openobserve_report` | Both, v1.2.0+ (the `/api/v2` reports API) | A report server, or Chrome plus a report user; SMTP to email |
| `openobserve_saved_view` | Both | Nothing |

All four were added in provider 1.8.0. Each imports as `{org_id}/{id}` or a bare
`{id}` in the provider's organization, except the domain, which is
`{org_id}/{status_page_id}/{domain_id}` or `{status_page_id}/{domain_id}`.

---

## 1. Status pages

A public page that shows the health of synthetic checks, grouped into
components, with uptime history. A component's status is the worst status of
its checks.

```hcl
resource "openobserve_status_page" "public" {
  name        = "Example status"
  description = "Live status of the Example services."
  visibility  = "public" # draft (default) | public | password

  brand_name   = "Example"
  accent_color = "#2563EB" # #RRGGBB only, checked during plan

  confirm_failures = 3 # 1 to 10, default 2: failed runs before an incident
  confirm_recovery = 2 # 1 to 10, default 2: passing runs before it resolves

  component {
    name      = "API"
    check_ids = [openobserve_synthetic.api.synthetic_id]
  }

  component {
    name        = "Website"
    description = "www.example.com"
    check_ids   = [openobserve_synthetic.web.synthetic_id]
  }
}

output "url" {
  value = openobserve_status_page.public.public_url # {endpoint}/status/{slug}
}
```

### Status pages are part of synthetics

The routes exist only when the server runs with `ZO_SYNTHETICS_ENABLED=true`,
which is the default. With it off, or on a server older than v1.2.0, every path
answers a bare 404. The provider tells that apart from a missing page (the
server's own "not found" has a JSON body) and says:

> `Status pages are not available on this server`

A synthetic check needs at least one probe location to be saved at all
(`validation: locations: at least one location is required`), so a page in a
fresh deployment needs a location registered first. A location that no agent
has checked in to accepts the check, which then never runs, and the page shows
no data.

### Visibility and the uptime clock

A page starts as `draft`, which only signed-in users can preview. `public`
publishes it at `public_url`; `password` publishes it behind `password`.
`visibility = "password"` without `password` is refused during plan
(`Missing password`).

**The first time a page leaves draft, the server starts its uptime history.**
Creating it as `public` starts the clock on the first apply.

`slug` is random, set by the server, and changes only if it is rotated in the
UI. `public_url` is built from the provider's `endpoint`, so behind a proxy it
is the address the provider uses, not necessarily the public one.

### Components are managed as a whole

The `component` blocks are the complete, ordered list. **A component added in
the UI is removed on the next apply.** A component keeps its `id`, and with it
its history, only while its `name` stays the same: the provider matches planned
components to existing ones by name, so renaming a component is a new component
with no history, and reordering keeps every id.

Every `check_ids` entry must be the `synthetic_id` of a check in the same
organization that the provider's user can read. On Enterprise an unreadable
check, or one that does not exist, answers 403 `read access to check`, which the
provider reports as `check not readable`. On open source a check that is not in
the organization answers 400 `validation: check {id} is not in this org`.

### Removed settings are cleared

The server's update changes only the fields it is sent, so the provider sends
every setting, and an optional one the configuration leaves out is sent empty.
**Removing `description`, `brand_name`, `accent_color`, `logo_img`,
`favicon_img` or `password` from the configuration clears it on the server.**
The string attributes reject `""` during plan: to clear one, remove it.

The booleans and counts have defaults (`noindex = true`,
`show_uptime_percent = true`, `show_timeline_bars = true`,
`show_response_time = false`, `confirm_failures = 2`, `confirm_recovery = 2`),
so removing one puts the default back.

### `confirm_after_secs` cannot be cleared

It opens an incident once a check has been failing for that many seconds, even
before `confirm_failures` runs have failed. **The server cannot unset it once
set**, so the attribute is Optional and Computed: leaving it out keeps whatever
the page has, and removing it from the configuration does not switch the timer
off. To disable it in practice, set a very large value such as `2147483647`
(the maximum the provider accepts). If you never want the timer, never set it.

**`0` does not mean off.** The provider accepts it, and the server then opens an
incident on the first failed run, because any failure has lasted at least 0
seconds.

### The password

Sensitive, and never read back: the server stores only a hash and reports only
whether one is set. A password **changed** outside Terraform is not detected;
one **added or removed** outside Terraform is. It is sent only when it changes,
because the server hashes it anew on every write. Importing a page that has a
password warns `Status page password not imported`; set `password` in the
configuration and the next apply sets it again.

**Leaving `password` out removes it.** A password the server reports but
Terraform does not know (imported, or added in the UI) shows as a change, and
the next apply clears it. Only `visibility = "password"` without `password` is
caught during plan; on any other visibility the removal shows only as an
in-place update of `password`.

### Logo and favicon are Enterprise

`logo_img` and `favicon_img` take base64 (`filebase64("logo.png")`). An
open-source server accepts them and silently drops them, so the provider reads
the page back and fails with `Status page logo_img was not saved` (or
`favicon_img`). The reverse, clearing one on open source, fails with
`... was not cleared`: only Enterprise changes them.

### A failed create is tainted, not orphaned

A page is created with only its name and description, then configured by an
update and a components write. If either fails, the page is recorded in state
so Terraform taints and replaces it rather than leaving it untracked.

A page deleted outside Terraform disappears from state on refresh and is
created again. If it is deleted between refresh and apply, the update fails with
`Status page not found`; apply again.

Notices (incidents and maintenance announcements on the page) are operational
and not managed.

---

## 2. Custom domains (Enterprise)

```hcl
resource "openobserve_status_page_domain" "status" {
  status_page_id = openobserve_status_page.public.status_page_id
  domain         = "status.example.com"
}

# Publish the proof with your DNS provider:
#   name  = openobserve_status_page_domain.status.txt_name   (_o2-verify.{domain})
#   value = openobserve_status_page_domain.status.txt_value
```

- `domain` must be lowercase, with at least one dot and no trailing dot, which
  is how the server stores it. Checked during plan.
- A domain can be claimed by **one page across the whole deployment**, not per
  organization.
- Every argument is `RequiresReplace`: a change releases the old claim and makes
  a new one, **with a new TXT record**.
- The server checks the TXT record in the background. `verification_state` is
  `pending`, `verified` or `failed` as of the last refresh; the provider never
  triggers a check (use "Verify now" in the UI).
- `txt_value` stops being returned once the domain is verified. The provider
  keeps the value it was given, but an import of a verified domain has
  `txt_value = null`.
- **Built-in TLS proves ownership by a CNAME, not a TXT record.** From
  OpenObserve v1.3.0, with `ZO_STATUS_PAGE_DOMAIN_TLS=built_in` (the default),
  the domain must be a CNAME to a `cname_target` the server assigns, and
  `txt_name` and `txt_value` are null. The resource does not expose
  `cname_target` yet: read it from the domain in the OpenObserve UI. Proxy mode
  (`ZO_STATUS_PAGE_DOMAIN_TLS=proxy`) uses the TXT record above.
- From OpenObserve v1.3.0, **deleting a page releases its domain claims**;
  older servers leave them claimed. Still delete the domain first so Terraform
  removes it from state: reference `status_page_id` from the domain and
  Terraform orders it that way.
- On open source the server refuses with a licence message, which the provider
  reports as `Status page custom domains require OpenObserve Enterprise`.

---

## 3. Scheduled reports

OpenObserve renders dashboard tabs on a schedule and emails them as PDF, PNG or
CSV. A report with no `emails` only renders, which warms the dashboards' cache.

```hcl
resource "openobserve_folder" "reports" {
  name        = "Team reports"
  folder_type = "reports"
}

resource "openobserve_report" "weekly" {
  name      = "weekly-checkout" # no spaces, / : # ? & % or quotes
  folder_id = openobserve_folder.reports.folder_id
  title     = "Checkout: last week"
  start     = "2027-01-04T08:00:00Z" # RFC 3339; write it in UTC
  emails    = ["checkout-team@example.com"]

  frequency {
    type = "weeks" # once | hours | days | weeks | months | cron
  }

  dashboard {
    dashboard_id = openobserve_dashboard.checkout.dashboard_id
    folder_id    = openobserve_dashboard.checkout.folder_id
    tabs         = ["default"]
    period       = "1w"
  }
}
```

### What the server needs

Rendering is done by a report server, `ZO_REPORT_SERVER_URL`, which defaults to
`http://localhost:5082`. A server whose `ZO_REPORT_SERVER_URL` is **empty**
renders reports itself and then refuses to save one unless it has:

| Missing | Server message fragment | Fix |
|---|---|---|
| Headless Chrome | `Chrome not enabled` | `ZO_CHROME_ENABLED=true` and `ZO_CHROME_PATH` |
| The report user | `Report username and password ENVs not set` | `ZO_REPORT_USER_NAME`, `ZO_REPORT_USER_PASSWORD` |
| SMTP, when `emails` is set | `SMTP configuration not enabled` | `ZO_SMTP_ENABLED=true` and the `ZO_SMTP_*` settings, or drop `emails` |

The provider names each of these in its diagnostic.

### Folders

Reports live in folders of `folder_type = "reports"`. `folder_id` defaults to
`default`, which the server creates when needed. **Changing `folder_id` moves
the report in place.** A nonexistent folder fails with
`Report folder not found`.

Names are unique within a folder, but the server enforces that on create only.
The provider checks a rename or a move itself and refuses with
`Report name already used` rather than letting two reports share a name.

The create endpoint returns no ID. The provider finds the new report by name in
the folder's list, and on Enterprise that list shows only reports the user may
list. If it is not there, the apply fails with
`Error finding the created report`, and the report exists on the server:
delete it in the UI or grant list access and import it. A report that was found
but failed to read back is recorded in state, so Terraform taints and replaces
it rather than leaving it untracked.

A report deleted outside Terraform disappears from state on refresh and is
created again; one deleted between refresh and apply fails the update with
`Report not found`, and applying again creates it.

### Every save reschedules the report

**For every frequency but `cron`, the server sets the next run to `start`
whenever the report is created, updated or moved.** With a `start` in the past,
an enabled report runs, and emails its recipients, right after each apply that
changes it. The plan warns:

> `The report will run right away`

Use a future `start`, or accept that each change sends one.

### Frequency rules (checked during plan)

| Rule | Message |
|---|---|
| A `frequency` block is required | `Missing frequency` |
| `type` is required | `Missing frequency type` |
| `cron` is required for `type = "cron"` | `Missing cron` |
| `cron` only with `type = "cron"` | `cron applies to cron frequencies only` |
| No `interval` for `once` or `cron` | `interval does not apply` |

`interval` defaults to 1 and counts hours, days, weeks or months (a month is
30 days). The server stores 0 for `once` and `cron`.

The **cron** expression has a seconds field: six fields, or seven with a year,
such as `0 0 9 * * MON`. `@hourly`, `@daily`, `@weekly`, `@monthly` and
`@yearly` are also accepted. During plan the provider refuses:

- five fields (`has 5 fields. The server needs six or seven`);
- a seconds field starting with `*`, which the server replaces with the second
  it saves at, so the stored schedule would differ from the configuration;
- leading or trailing whitespace, which the server trims.

A cron schedule is read in `timezone` (IANA name, default `UTC`). In a numeric
day of week 1 is Sunday, so prefer `SUN` to `SAT`. `timezone_offset` (minutes)
is used only when the server does not know the `timezone` name.

`align_time` (default `true`) rounds each next run down to a whole multiple of
the interval in `timezone`; it is ignored for cron.

### Dashboard rules (checked during plan)

- At least one `dashboard` block, and a dashboard appears once.
- `period` (relative, such as `15m`, `1d`, `1w`, `1M`, default `1w`) **or**
  `from` and `to` together (RFC 3339), never both; `to` must be after `from`.
- `email_attachment_type = "inline"` needs `report_type = "png"` or `"csv"`. A
  PDF is always attached.
- `attachment_width` and `attachment_height` together or neither.
- `tabs` takes tab IDs (`tabId` in the dashboard JSON, `default` for the first
  tab of a new dashboard). **The server renders only the first.** A wrong tab
  fails with `Some dashboards/tabs not found`.
- Each block's `folder_id` is the **dashboard's** folder, not the report's.

### Import

```bash
terraform import openobserve_report.weekly default/3Mpd1xW9rPHm0RuCIQQiukmZH6y
```

`start` is read back in UTC. A configuration that writes the same instant with
an offset plans an update that changes nothing on the server **but reschedules
the report**. Dashboards are read back in the order the server returns them,
normally the saved order; write the blocks in that order, because a different
order plans an update, and every update reschedules. Import needs permission to
list reports, or it fails with `Report folder not found`.

---

## 4. Saved views

A named snapshot of the logs, traces or metrics explorer page.

```hcl
resource "openobserve_saved_view" "checkout_errors" {
  name      = "Checkout errors"
  view_type = "logs" # logs (default) | traces | metrics_explorer
  data      = file("${path.module}/views/checkout-errors.json")
}
```

- `data` is the UI's own document and its layout changes between releases. The
  server stores it as sent and checks nothing. **The practical workflow is to
  save the view in the UI, import it, and copy `data` from state into a file.**
- `data` is compared as JSON, so the server's formatting and key order do not
  show as a diff.
- `name` is unique per type ignoring ASCII case. A clash answers
  `already exists in this organization`.
- `view_type` is `RequiresReplace`: the server keeps the type a view was created
  with. A view saved without a type reads back as `logs`.

```bash
terraform import openobserve_saved_view.checkout_errors default/3Mpd1xglV84doULvJ4rlY1Ic8ua
```

The view ID is in `GET /api/{org_id}/savedviews`.
