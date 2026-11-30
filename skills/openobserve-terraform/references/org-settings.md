# Organization and instance settings

| Resource | Edition | Scope | Destroy |
|---|---|---|---|
| `openobserve_org_settings` | Both | One per organization | Changes nothing |
| `openobserve_password_policy` | Enterprise v1.2.0+ | One per **instance**, on `_meta` | Changes nothing unless `reset_on_destroy` |
| `openobserve_alert_calibration_config` | Enterprise v1.2.0+, `O2_ALERT_CALIBRATION_ENABLED` (on by default) | One per organization | Changes nothing unless `reset_on_destroy` |
| `openobserve_rum_token` (data source) | Both | The signed-in user's token for one organization | n/a |

The three resources were added in provider 1.8.0, the data source in 1.7.0.

All three resources are **singletons**: the object always exists on the server,
so creating the resource adopts it, and destroying it cannot delete it. Declare
each at most once per organization (once per instance for the password policy).
Two declarations fight over one object and never settle.

The resources differ in one way that matters more than anything else on this
page:

| Resource | An attribute left out of the configuration |
|---|---|
| `openobserve_org_settings` | **Is not managed.** The server's value is kept and read into state |
| `openobserve_password_policy` | **Is set to the server default** on every write |
| `openobserve_alert_calibration_config` | **Is set to the default** on every write |

So adding `openobserve_password_policy` with only `min_length` set resets every
other part of the policy to the defaults, while adding `openobserve_org_settings`
with only `scrape_interval` set touches nothing else.

### `reset_on_destroy`

On the password policy, alert calibration and fleet settings, destroy only
drops the resource from state by default. With `reset_on_destroy = true` it
writes the server's defaults. Alert calibration and fleet settings always warn
in the plan before that destroy; the password policy warns only when the
defaults are stricter than the policy in force, because only then are users
flagged for a reset.

**It is not sent to the server and is read from state at destroy time.** Setting
it and destroying in the same run has no effect: apply the change to
`reset_on_destroy` first, then destroy.

---

## 1. Organization settings

```hcl
resource "openobserve_org_settings" "this" {
  trace_id_field_name     = "trace_id"
  span_id_field_name      = "span_id"
  scrape_interval         = 15
  enable_streaming_search = true
  max_series_per_query    = 50000 # 1000 to 1000000

  cross_links = [{
    name   = "Open trace"
    url    = "https://tracing.example.com/trace/{trace_id}"
    fields = ["trace_id"] # show only on records that have one of these
  }]
}
```

### Only the attributes you set are managed

The server merges each write into what it holds, and the provider does the
same: only configured attributes are sent. Every other setting keeps its server
value, which is read into state so it is visible.

**Removing an attribute from the configuration stops managing it and leaves the
server's value as it is.** It does not revert. To change something back, set it
explicitly. `cross_links = []` removes every link; leaving `cross_links` out
leaves them alone.

Three settings **cannot be unset on the server once set**:
`light_mode_theme_color`, `dark_mode_theme_color` and `max_series_per_query`.

### Defaults come from the server's environment until the first write

Until anything is written to an organization's settings, the server does not
store them and they follow its environment (`ZO_DEFAULT_SCRAPE_INTERVAL`, the
default theme colors). **The first write stores every setting**, those included,
and from then on they keep the stored value even if the environment changes.

### Read-only settings

`streaming_aggregation_enabled` and `min_auto_refresh_interval` are computed
only. OpenObserve v1.2.0 ignores them on write (`ZO_MIN_AUTO_REFRESH_INTERVAL`
sets the latter).

### Enterprise-only: `claim_parser_function`

The VRL function that maps SSO token claims to roles. An open-source server
compiles it out of the write:

- written alone, the server answers `No valid field found`, which the provider
  reports as `OpenObserve applied none of the organization settings`;
- written with other settings, it is accepted and dropped, and the read-back
  fails with `OpenObserve did not keep some organization settings`, naming it.

The provider reads back after a write (retrying a few times, because each node
serves settings from its own cache) and fails with that same message for any
setting the server did not keep.

### Destroy

Destroy only removes the resource from state. The server has no way to reset
the settings, and several defaults come from its environment anyway.

```bash
terraform import openobserve_org_settings.this default
```

---

## 2. Password policy (Enterprise)

```hcl
resource "openobserve_password_policy" "this" {
  min_length        = 15
  max_length        = 128
  require_uppercase = true
  require_lowercase = true
  require_digit     = true
  require_special   = true

  rotation_days         = 90 # 0 (default) disables rotation
  rotation_warning_days = 14 # at most rotation_days; default 7
  history_count         = 5  # 0 (default) disables reuse prevention

  lockout = {
    threshold  = 5  # 0 disables lockout
    start_secs = 60 # at most max_secs
    max_secs   = 3600
    backoff    = "exponential" # or linear
  }

  cookie_max_age_secs = 43200 # 0 uses ZO_COOKIE_MAX_AGE
  reset_on_destroy    = false
}
```

### It lives on `_meta` and applies to every organization

The policy is instance-wide: authored on the meta organization `_meta` and
enforced everywhere. `org_id` defaults to `_meta`, **not** to the provider's
`org_id`, and any other value is refused during plan. Import with `_meta`
(`terraform import openobserve_password_policy.this _meta`); any other ID is
refused. The provider's user must be root or an admin of `_meta`, or the server
answers 403, reported as `permission denied` with that requirement.

### Every write replaces the whole policy

There is one policy, adopted on create. The server replaces it on every write,
so **an attribute left out is set to the server's default, not kept.** The
defaults are strict: 15 to 128 characters, every character class required,
lockout after 5 failures.

### Tightening flags users for a password reset

**Raising the complexity requirements flags every native user except root for a
forced password reset at their next sign-in.** That happens when `min_length`
grows, `max_length` shrinks, or a `require_*` turns on, including when a destroy
with `reset_on_destroy` restores the strict defaults over a looser policy.

- The plan warns: `This change raises the password complexity requirements`
  (or, on destroy, `Destroying the password policy raises its complexity
  requirements`).
- The apply reports how many were flagged: `Users flagged for a password reset`.

**Manage the policy as root.** A flagged or expired user, the provider's own
included, is refused every request until it sets a new password; the provider
reports that as `The provider's user must reset its password`. Root is never
flagged, and is exempt from rotation and lockout unless `apply_to_root = true`.
Leave that off: a locked-out root has no remedy from inside the product.

### Cross-field rules (checked during plan)

| Rule | Message |
|---|---|
| `max_length` from `min_length` to 128 | `max_length below min_length` |
| `rotation_warning_days` at most `rotation_days` when rotation is on | `Warning longer than rotation` |
| `history_max_retained` (default 30) at least `history_count` | `Too little password history kept` |
| `lockout.start_secs` at most `lockout.max_secs` (default 3600) | `Lockout starts above its maximum` |

Each default is a trap in one direction: `rotation_days = 5` alone fails
because the warning defaults to 7, and `history_count = 40` alone fails because
retention defaults to 30.

---

## 3. Alert calibration config (Enterprise)

How often OpenObserve reviews an organization's alerts for noise, silence and
delivery failures, and over how much history.

```hcl
resource "openobserve_alert_calibration_config" "this" {
  enabled           = true
  frequency_minutes = 720   # 60 to 43200, default 1440
  window_minutes    = 10080 # 1 to 129600, default 43200
  reset_on_destroy  = false
}
```

- Every organization has one config, which the server creates with defaults.
  Creating the resource overwrites it; an attribute left out is set to its
  default.
- With `O2_ALERT_CALIBRATION_ENABLED=false` the server answers 404
  `Alert calibration is disabled`. A create or update fails with
  `Alert calibration is disabled on this server`. A refresh only **warns** and
  keeps the last known state, and a destroy with `reset_on_destroy` warns
  `Alert calibration config not reset` and drops it from state, so switching the
  feature off never strands the resource.
- On open source the route does not exist:
  `Alert calibration requires OpenObserve Enterprise v1.2.0 or later`.

```bash
terraform import openobserve_alert_calibration_config.this default
```

---

## 4. RUM token (data source)

```hcl
data "openobserve_rum_token" "app" {
  org_id = "default"
}

output "rum_client_token" {
  value     = data.openobserve_rum_token.app.token # what the RUM SDK sends as o2-api-key
  sensitive = true
}
```

- The browser RUM intake (`/rum/v1/{org_id}/...`) accepts **only a user's RUM
  token, not an ingestion token.** An `openobserve_ingestion_token` does not
  work here.
- Every org membership has its own RUM token, and the server returns it **only
  to that signed-in user**. The data source therefore reads the token of the
  user the provider signs in as; `user` says who that is.
- For root the server returns the same token for every organization (root's
  membership lives in `default`), and the intake accepts it for any
  organization. For anyone else it is that membership's token, accepted by that
  organization only.
- To read a per-organization token, create a dedicated member of the
  organization and read through a **provider alias** that signs in as it, with
  `depends_on` on the `openobserve_user` so the user exists first.
- A user with no token fails with `No RUM token`.
