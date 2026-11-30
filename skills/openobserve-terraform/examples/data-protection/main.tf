# Sensitive data redaction and encryption keys.
#
# Requires OpenObserve Enterprise v1.2.0 or later. Regex patterns, their
# stream associations and cipher keys are all Enterprise features; an
# open-source server is refused with a diagnostic saying so. The `Detect`
# policy additionally needs ZO_SDR_DETECT_POLICY_ENABLED=true on the server.
#
# Credentials come from the environment: OPENOBSERVE_ENDPOINT,
# OPENOBSERVE_USERNAME, OPENOBSERVE_PASSWORD, OPENOBSERVE_ORG_ID.

terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "~> 1.8"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.6"
    }
  }
}

provider "openobserve" {}

# --- redaction ---------------------------------------------------------------

# The association writes the stream's settings, so the stream has to exist
# first. Ingestion creates streams in a live system; in a fresh org, declare it.
resource "openobserve_stream" "app" {
  name        = "tf_sk_dp_app"
  stream_type = "logs"
}

# Hyperscan (Vectorscan) dialect: a PCRE subset with no backreferences and no
# lookaround. The server compiles it, not the plan, so a pattern Go accepts can
# still be refused on apply.
#
# Only `pattern` changes in place. A new name or description replaces the
# pattern, and a pattern still applied to a field cannot be deleted, so the
# replacement goes through only when its associations are removed first.
resource "openobserve_regex_pattern" "email" {
  name        = "tf_sk_email"
  description = "Email addresses"
  pattern     = "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}"
}

# One resource per (stream, field, pattern). Associations made in the UI on
# the same stream are left alone.
resource "openobserve_stream_pattern_association" "app_message_email" {
  # Interpolating both is what orders the writes: the stream before the
  # association, and on delete the association before the pattern.
  stream_name = openobserve_stream.app.name
  stream_type = "logs"
  field       = "message"
  pattern_id  = openobserve_regex_pattern.email.pattern_id

  policy   = "Redact"      # Redact | Hash | DropField | Detect (case-sensitive)
  apply_at = "AtIngestion" # AtIngestion | AtSearch | Both
}

# --- encryption key ----------------------------------------------------------

# 64 random bytes, which is the size an aes-256-siv key must decode to. The
# value lives in Terraform state, as every local key does.
resource "random_bytes" "app_key" {
  length = 64
}

# Used from SQL as encrypt(field, 'tf_sk_app_key') and decrypt(...).
resource "openobserve_cipher_key" "app" {
  name = "tf_sk_app_key"

  mechanism = {
    type             = "simple"
    simple_algorithm = "aes-256-siv"
  }

  # The server masks the key material, so it is never read back and a change
  # made outside Terraform is not detected. Changing it here updates the key
  # in place WITHOUT re-encrypting anything: data encrypted with the old
  # material can no longer be decrypted.
  store = {
    type  = "local"
    local = random_bytes.app_key.base64
  }
}

output "pattern_id" {
  value = openobserve_regex_pattern.email.pattern_id
}

output "association_import_id" {
  value = openobserve_stream_pattern_association.app_message_email.id
}
