# Pattern associations need OpenObserve Enterprise (tested against v1.2.0).
# The Detect policy also needs ZO_SDR_DETECT_POLICY_ENABLED=true on the server.

resource "openobserve_stream" "app" {
  name        = "app"
  stream_type = "logs"
}

resource "openobserve_regex_pattern" "email" {
  name    = "email"
  pattern = "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}"
}

# Redact email addresses in the `message` field as logs are ingested.
resource "openobserve_stream_pattern_association" "app_message_email" {
  # Referencing the stream and the pattern orders the writes: the stream is
  # created first, and on destroy the association goes before the pattern,
  # which the server refuses to delete while it is in use.
  stream_name = openobserve_stream.app.name
  stream_type = "logs"
  field       = "message"
  pattern_id  = openobserve_regex_pattern.email.pattern_id
  policy      = "Redact"
  apply_at    = "AtIngestion"
}
