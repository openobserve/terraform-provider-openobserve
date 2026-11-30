# The password policy needs OpenObserve Enterprise v1.2.0 or later, and a
# provider user who is root or an admin of the meta organization `_meta`. It
# applies to every organization of the instance.
#
# Every write replaces the whole policy: an attribute left out takes the
# server's default. Raising the complexity requirements (a longer min_length,
# a shorter max_length, or a require_* turned on) flags every native user
# except root for a password reset at their next sign-in.

resource "openobserve_password_policy" "this" {
  # Complexity, at the server's defaults.
  min_length        = 15
  max_length        = 128
  require_uppercase = true
  require_lowercase = true
  require_digit     = true
  require_special   = true

  # Passwords expire after 90 days, with a warning two weeks ahead, and the
  # last five cannot be reused.
  rotation_days         = 90
  rotation_warning_days = 14
  history_count         = 5

  # Lock an account for a minute after 5 failures, doubling up to an hour.
  lockout = {
    threshold  = 5
    start_secs = 60
    max_secs   = 3600
    backoff    = "exponential"
  }

  # Sign-in cookies last 12 hours.
  cookie_max_age_secs = 43200

  # Destroying this resource leaves the policy on the server as it is. Set
  # this to have destroy restore the server's strict defaults instead.
  reset_on_destroy = false
}
