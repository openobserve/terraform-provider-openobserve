# Fleet management for OpenTelemetry collectors

| Resource | Purpose |
|---|---|
| `openobserve_fleet` | A group of collectors with its own settings overrides |
| `openobserve_fleet_config` | A collector configuration, and its published versions |
| `openobserve_fleet_token` | An enrollment token collectors join a fleet with |
| `openobserve_fleet_settings` | The organization's fleet defaults, target version and restricted components |

All four were added in provider 1.8.0 and need **OpenObserve Enterprise v1.2.0
or later**. Fleet management is **on by default**; `O2_FLEET_ENABLED=false`
turns it off. The provider distinguishes the three ways it can be missing:

| Server | Diagnostic |
|---|---|
| Open source, or older than v1.2.0 (403 `Not Supported`, or a plain-text 404) | `Fleet management requires OpenObserve Enterprise v1.2.0 or later` |
| Enterprise with `O2_FLEET_ENABLED=false` (503 on every change) | `Fleet management is disabled on this server` |
| Missing permission (403) | `permission denied`, naming the RBAC resource: `fleets` for fleets and tokens, `fleet_configs` for configurations, `fleet_management` for the settings |

Collectors connect over OpAMP. Terraform manages the objects they are
configured from; collectors themselves, and which version a fleet runs, are not
managed (see the last section).

---

## 1. Fleets

```hcl
resource "openobserve_fleet" "edge" {
  name = "Edge nodes"

  # Overrides of openobserve_fleet_settings.fleet_defaults. Omit a setting, or
  # the whole block, to inherit the organization default.
  settings = {
    heartbeat_interval_secs = 15 # 5 to 3600
    retention_days          = 0  # 0 keeps offline collectors forever, max 3650
    gate = {
      observe_secs = 300 # 0 to 86400
      window_secs  = 120 # 30 to 86400
      pass_percent = 99  # 1 to 100
    }
  }
}
```

- `name` is unique in the organization, at most 256 characters, no leading or
  trailing whitespace, and not `default` (refused during plan). Renaming is in
  place. A taken name fails with `Fleet name already exists`, on create or
  rename.
- `gate` is all or nothing: its three attributes are required, so to override
  one, write all three. Leaving `gate` out inherits the whole default gate.
- The overrides are written with a PUT that replaces every override, so a
  setting removed from the configuration is cleared and inherits the default
  again.
- Every organization has a built-in fleet with the id **`default`**. It cannot
  be renamed, deleted, or imported (`The default fleet cannot be imported`), so
  it is not managed by this resource. Tokens default to it.

### Deleting a fleet

The server refuses while the fleet holds collectors or has enrollment tokens
that are not revoked:

> `Fleet is still in use`

Destroying the `openobserve_fleet_token` resources revokes them, so with the
tokens interpolating `fleet_id`, Terraform revokes them before deleting the
fleet. Collectors have to be removed or moved in the Fleet UI. Deleting a fleet
also deletes its revoked tokens and its rollout history.

```bash
terraform import openobserve_fleet.edge default/7533184784491610112
```

---

## 2. Collector configurations

```hcl
resource "openobserve_fleet_config" "otlp_gateway" {
  config_id   = "otlp-gateway" # also its name
  description = "OTLP in, OpenObserve out"
  message     = "Batch before export" # recorded on the version this apply publishes
  yaml        = file("${path.module}/collectors/otlp-gateway.yaml")
}
```

### Every YAML change publishes an immutable version

Creating the resource publishes `yaml` as version 1; every change to `yaml`
publishes the next version. `latest_version` is its number. **Publishing
deploys nothing**: a fleet runs a version only once a rollout to it is started.

- `yaml` is stored exactly as written, so whitespace edits publish a version too.
- Changing only `message` publishes nothing; it is recorded with the next change
  to `yaml`. An import reads the latest version's message.
- A version published outside Terraform shows as a change to `yaml`, and the
  next apply publishes the configured YAML again as a newer version.
- The server's **draft** (what the UI editor saves) is not managed.

### Validation happens during plan, by the server

The plan sends `yaml` to the server's validate endpoint. The server refuses a
configuration with no pipelines, with undefined components, with URL providers,
or with a component the organization restricts
(`openobserve_fleet_settings.restricted_components`). That surfaces as a plan
error, `Invalid collector configuration`, listing each problem; warnings
surface as `Collector configuration warnings` and the publish goes ahead.

Two limits of plan-time validation:

- It checks against the restrictions **in force at plan time**, not ones the
  same apply changes. Adding a restricted component and a configuration using it
  in one apply plans clean and fails on publish.
- If the server cannot validate yet (for example the org is created in the same
  apply), the plan does not fail; the apply reports any problem.

### Identifiers and replacement

- `config_id`: 1 to 63 lowercase letters, digits and `-`, starting with a letter
  or digit. `new` and `validate` are reserved. Changing it replaces.
- `description`: at most 1024 characters. **The server has no way to change it,
  so changing it replaces the configuration**, which deletes its published
  versions, and fails while a fleet runs it.
- The server refuses to delete a configuration a fleet runs or is rolling out,
  or that a collector is assigned: `Fleet configuration is still in use`. Roll
  those fleets out to another configuration first.
- A `config_id` already taken fails with `Fleet configuration already exists`.
  Because the id is the name, a replacement under `create_before_destroy`
  collides with the configuration it replaces.

### Credentials in the YAML

The server masks credentials in the YAML for a user without **write** access to
`fleet_configs`. A provider user with read-only access sees the masked text, and
every plan shows a change to `yaml`. Give the provider's user write access.

```bash
terraform import openobserve_fleet_config.otlp_gateway default/otlp-gateway
```

Set `description` to the server's value before planning after an import: a
different one replaces the configuration and deletes its versions.

---

## 3. Enrollment tokens

```hcl
resource "openobserve_fleet_token" "edge_helm" {
  name            = "edge-helm-v1" # bump the suffix when changing anything
  fleet_id        = openobserve_fleet.edge.fleet_id # default: the built-in fleet
  expires_in_days = 90 # 1 to 3650; omit for never
  max_uses        = 50 # at least 1; omit for unlimited
}

output "edge_token" {
  value     = openobserve_fleet_token.edge_helm.token # o2ft_..., in state
  sensitive = true
}
```

### Revoke, never delete or edit

The server can neither change nor delete a token, only revoke it. So **every
argument is `RequiresReplace`, and destroy revokes**, which also disconnects
the collectors that enrolled with it.

### A revoked token keeps its name

A revoked token stays on the server, name included, until its fleet is deleted,
which for the built-in `default` fleet is **never**. Names are unique among all
tokens of the organization, revoked ones included. So:

- **A replacement that keeps the same `name` is refused during plan**:
  `Replacing an enrollment token needs a new name`. Change `name` together with
  the other argument, for example with a version suffix.
- When the new `fleet_id` is not known at plan time, the provider can only warn
  (`Enrollment token may need a new name`), because deleting the old fleet in
  the same apply would free the name. For a token in the `default` fleet it is
  still an error.
- The plan cannot check `terraform apply -replace`, a tainted token, or a token
  revoked outside Terraform (which is removed from state on refresh). Each of
  those also needs a new `name`.

### Import

```bash
terraform import openobserve_fleet_token.edge_helm default/3MpdCIxaLtg0IChRs5HDXzp2fGe
```

The secret is imported only when the provider's user may change the token's
fleet; otherwise `token` is null. A revoked token cannot be imported
(`Enrollment token is revoked`). `uses` is refreshed on every read.

---

## 4. Organization fleet settings (singleton)

```hcl
resource "openobserve_fleet_settings" "this" {
  target_collector_version = "0.163.1"   # MAJOR.MINOR.PATCH; others show outdated
  restricted_components    = ["exec", "file"]

  fleet_defaults = {
    heartbeat_interval_secs = 30 # default 30
    retention_days          = 14 # default 30
    # offline_heartbeats 3, offline_ratio_percent 20, phase_timeout_secs 1800,
    # gate { observe_secs 600, window_secs 300, pass_percent 95 }
  }

  reset_on_destroy = false
}
```

- **One per organization.** Declare it at most once. Creating it **overwrites**
  whatever the organization has, and every argument left out is set to the
  server's default: this is a full replace, not a merge.
- `restricted_components` are component types (letters, digits and `_`,
  starting with a letter, at most 63). The server matches them ignoring case and
  `_`, so `otlp_http` and `otlphttp` are the same type; listing both is refused
  during plan (`Duplicate restricted component`).
- **Destroy leaves the settings as they are** and only drops the resource from
  state. With `reset_on_destroy = true`, destroy writes the server defaults,
  clearing the target version and restricted components, and the plan warns
  `Destroying the fleet settings resets them to the defaults`.
- `reset_on_destroy` is not sent to the server. It is read from state at destroy
  time, so **apply a change to it before destroying** for it to take effect.

```bash
terraform import openobserve_fleet_settings.this default
```

---

## 5. Why there is no deployment or rollout resource

Which configuration version a fleet runs, its *desired version*, is set with
`PUT /api/{org}/fleet/fleets/{fleet_id}/desired`, which the server documents as
"Change a fleet's desired version, which starts a rollout". A rollout is a
process, not a setting: it moves through phases, measures each against the
health gate, and can halt, be resumed, skipped or rolled back through their own
endpoints (`/fleet/rollouts/{id}/resume`, `/skip`, `/rollback`). Each phase may
take up to `phase_timeout_secs` (as much as a day) to converge, so a fleet can
sit part-way between two versions for a long time, or indefinitely if a rollout
halts.

A Terraform resource for it would have to either block the apply until every
collector converges, or report drift for the whole time a rollout is in flight
and fight a rollback made by an operator. Neither is a sound declarative model,
so the provider stops at **publishing** versions (`openobserve_fleet_config`)
and leaves **deploying** them to the Fleet UI or the API. Rollout gates and
timeouts, which are settings, are managed on `openobserve_fleet.settings` and
`openobserve_fleet_settings.fleet_defaults`.
