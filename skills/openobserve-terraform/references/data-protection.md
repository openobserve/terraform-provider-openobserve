# Sensitive data redaction and cipher keys

| Resource | Edition | Needs |
|---|---|---|
| `openobserve_regex_pattern` | Enterprise (tested on v1.2.0) | Nothing |
| `openobserve_stream_pattern_association` | Enterprise (tested on v1.2.0) | `Detect` needs `ZO_SDR_DETECT_POLICY_ENABLED=true` |
| `openobserve_cipher_key` | Enterprise (tested on v1.2.0) | With `store.type = "akeyless"`, the Akeyless gateway must be reachable from the server |

All three were added in provider 1.8.0. Without them the server answers 403
`not supported` (for regex patterns, also any build without the `vectorscan`
feature) or a 404 without the routes, which the provider turns into
`Regex patterns require OpenObserve Enterprise` or
`Cipher keys require OpenObserve Enterprise`.

The runnable version of this page is `examples/data-protection/main.tf`.

---

## 1. Regex patterns

A pattern does nothing on its own. It is the building block that an
association applies to a stream field.

```hcl
resource "openobserve_regex_pattern" "email" {
  name        = "email"
  description = "Email addresses"
  pattern     = "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}"
}
```

### The dialect is Hyperscan, and only the server checks it

The server compiles patterns with Hyperscan (Vectorscan), a subset of PCRE:
**no backreferences and no lookaround.** It compiles with DOTALL and MULTILINE,
so `.` matches newlines and `^`/`$` match at line ends. The provider does not
validate the pattern during plan, because Go's regexp dialect differs, so a
pattern that looks fine is refused on apply with:

> `Error in creating block db for given pattern : check if given pattern is correct`

That message names nothing; read it as "this is not Hyperscan syntax". Remember
the HCL escaping: `\.` in the regex is `"\\."` in a string.

### Only `pattern` changes in place

The server's update replaces the regular expression and ignores `name` and
`description`. So **a new `name` or `description` replaces the pattern**, with a
new `pattern_id`. `name` is unique in the organization and cannot contain `:`.

### A pattern in use cannot be deleted

The server refuses while any stream field still uses it:

> `Cannot delete pattern, associated with ["default/logs/app:message"]`

which also means it cannot be **replaced** while associated. Interpolate
`pattern_id` into the associations: a replacement of the pattern then also
replaces each association, and Terraform removes the associations before the
pattern and creates them after it. Verified against Enterprise v1.2.0: changing
`description` with an interpolated `pattern_id` replaces both cleanly.

With a hardcoded `pattern_id`, or an association made in the UI, the delete
fails with `Regex pattern is still applied to stream fields`. Remove the
association first (stream settings, Sensitive Data Redaction in the UI).

### Registry lag

The server keeps an in-memory registry of patterns that lags its database, and
on a cluster each node has its own. The provider retries a write that names a
pattern the registry does not know yet (up to 30 seconds), and a delete refused
because a node still sees an association removed a moment earlier. If the lag
outlasts the wait, the error says to apply again.

```bash
terraform import openobserve_regex_pattern.email default/7533183168287866880
```

IDs are listed by `GET /api/{org_id}/re_patterns`.

---

## 2. Stream pattern associations

Applies one pattern to one field of one stream.

```hcl
resource "openobserve_stream_pattern_association" "app_message_email" {
  stream_name = openobserve_stream.app.name # interpolate, see below
  stream_type = "logs"                      # logs (default) | metrics | traces
  field       = "message"
  pattern_id  = openobserve_regex_pattern.email.pattern_id

  policy   = "Redact"      # Redact | Hash | DropField | Detect
  apply_at = "AtIngestion" # AtIngestion (default) | AtSearch | Both
}
```

### Policies and when they apply

| `policy` | Effect |
|---|---|
| `Redact` | Matching text replaced with `[REDACTED]` |
| `Hash` | Matching text replaced with a hash |
| `DropField` | The whole field is dropped |
| `Detect` | Counted only, nothing changed. **Needs `ZO_SDR_DETECT_POLICY_ENABLED=true`**, otherwise `The Detect policy is disabled on this server` |

| `apply_at` | Effect |
|---|---|
| `AtIngestion` | Stored data is changed: records ingested while it applies are stored redacted, hashed or without the field |
| `AtSearch` | Stored data is kept; results are changed |
| `Both` | Both |

The server's refusal reads
`the Detect policy requires ZO_SDR_DETECT_POLICY_ENABLED=true on this node`. The
flag gates **authoring only**, and it is per node: a node without it still
honours a `Detect` association written through one that has it, as count-only.
On a cluster, set it on every node that can answer the API.

Both enums are **case-sensitive**. `policy` and `apply_at` update in place;
`stream_name`, `stream_type`, `field` and `pattern_id` replace.

### One association per resource, others left alone

The server keeps a stream's associations as one list in its settings, updated by
`{add, remove}` deltas. Each resource owns exactly one
(stream, field, pattern) entry and leaves the rest, including ones made in the
UI. An update is sent as a remove of the old entry plus an add of the new one.

Creating one that already exists is **not adopted**: it fails with
`Pattern association already exists` and prints the ID to import it with. The
takeover is meant to be explicit.

### The stream must exist, and must be written first

The association is a stream settings write, so the stream has to exist
(`Stream not found` otherwise). The server does not check that `field` exists.
A `pattern_id` the server does not know fails with `Regex pattern not found`.

**Set `stream_name` from the `openobserve_stream` resource.** Both resources
update the same stream settings, and the server does not merge concurrent
updates, so two unordered writes can lose one of them. The interpolation orders
them.

Deleting the stream deletes all of its associations; destroying an association
whose stream is gone is not an error.

### Cluster read-back

After a write the provider reads the association back until it shows the
planned `policy` and `apply_at`, for up to 30 seconds, because on a cluster the
node that answers may not have applied a change another node handled.

- On **create**, a node that still reports the old values is a **warning**
  (`Pattern association does not read back as planned`): the association is
  stored and recorded in state, and failing would taint it, so the next apply
  would remove and re-add it and leave a gap in redaction.
- On **update** the same condition is an **error**; apply again once the
  cluster has caught up.
- An association the server accepted but does not report at all fails with
  `Pattern association not kept by the server`. On open source this is the
  expected answer: the settings endpoint accepts the update and ignores it.

```bash
terraform import openobserve_stream_pattern_association.app_message_email \
  default/logs/app/message/7533183168287866880
```

The ID is `{org_id}/{stream_type}/{stream_name}/{field}/{pattern_id}`, or without
the leading `{org_id}/`.

---

## 3. Cipher keys

Keys for the `encrypt` and `decrypt` SQL functions, which refer to a key by
name: `SELECT decrypt(field, 'app_key') ...`.

```hcl
resource "random_bytes" "app_key" {
  length = 64
}

resource "openobserve_cipher_key" "app" {
  name = "app_key"

  mechanism = {
    type             = "simple"      # simple | tink_keyset
    simple_algorithm = "aes-256-siv" # the only one; required for simple
  }

  store = {
    type  = "local"                      # local | akeyless
    local = random_bytes.app_key.base64
  }
}
```

### Store variants

The schema is a set of tagged unions. Each `type` needs its matching sibling and
forbids the others; the provider enforces this during plan
(`Missing store.local`, `Unexpected store.akeyless`, and so on).

| Discriminant | Values and required sibling |
|---|---|
| `mechanism.type` | `simple` (with `simple_algorithm`), `tink_keyset` (none) |
| `store.type` | `local` (with `local`), `akeyless` (with `akeyless`) |
| `store.akeyless.auth.type` | `access_key` (with `access_key`), `ldap` (with `ldap`) |
| `store.akeyless.store.type` | `static_secret` (with a secret path), `dfc` (with `name`, `encrypted_data`, optional `iv`) |

For `simple`/`aes-256-siv` with a local store, `local` must be **64 random bytes
in standard base64** (with padding). The provider decodes it during plan and
refuses a wrong length, invalid base64, or a line break (`Invalid aes-256-siv
key`). `openssl rand -base64 64` wraps its output, so strip newlines:
`openssl rand -base64 64 | tr -d '\n'`, or `trimspace(file(...))` for a file. The
`random_bytes` resource's `base64` attribute is already in the right form. For
`tink_keyset`, `local` is the keyset JSON holding an AES-SIV key.

The server tests every key by encrypting a test string with it. A key that does
not suit the mechanism, or an Akeyless store the server cannot reach, is refused
on apply with a 400.

`name` is unique in the organization, cannot contain `:`, and cannot be `bulk`
(a server route) or `__default__` (the organization's system data key).

### Secrets are never read back

The server masks the local key, the Akeyless access ID, the access key and the
LDAP credentials. The provider keeps the configured values in state, so:

- **a change made outside Terraform to any of them is not detected;**
- **an import has no secrets in state**, so the first plan after it shows
  `store.local` (or the Akeyless credentials) being added, and the apply sends
  them again. Verified against Enterprise v1.2.0: one in-place update, then a clean plan.

All of them are in Terraform state in plain text. Treat state as a secret.

### Changing key material does not re-encrypt

**Changing `store.local`, or the Akeyless store or secret the material comes
from, updates the key in place and re-encrypts nothing.** Data encrypted with the
old material can no longer be decrypted with this key. There is no warning in
the plan beyond the in-place update itself; treat a change to these attributes
as a data migration.

Changing only the Akeyless credentials is safe as long as they still reach the
same key material.

**Changing `name` replaces the key.** With the same material, data still
decrypts, but only under the new name, so every query using the old name fails.

```bash
terraform import openobserve_cipher_key.app default/app_key
```

A bare `{name}` also works; a name containing `/` needs the `{org_id}/` prefix.
