# Saved views work on the open-source and Enterprise editions (v1.2.0).
#
# `data` is the search state the UI serializes when it saves a view: the
# stream, query, time range, selected fields and layout. Its layout is the
# UI's own and large, so the practical way to manage a view is to save it in
# the UI, import it, and keep `data` from `terraform state show` in a file.
resource "openobserve_saved_view" "checkout_errors" {
  name      = "Checkout errors"
  view_type = "logs"
  data      = file("${path.module}/views/checkout-errors.json")
}

# A small view written by hand. The UI fills in what it needs when it loads
# a view, but a document it does not expect may not load as intended.
resource "openobserve_saved_view" "slow_traces" {
  name      = "Slow traces"
  view_type = "traces"
  data = jsonencode({
    query = "duration > 1000000"
  })
}
