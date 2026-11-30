# Regex patterns need OpenObserve Enterprise (tested against v1.2.0).
# A pattern does nothing until it is applied to a stream field with
# openobserve_stream_pattern_association.

resource "openobserve_regex_pattern" "email" {
  name        = "email"
  description = "Email addresses"
  # Hyperscan (PCRE subset) syntax: no backreferences or lookaround.
  pattern = "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}"
}
