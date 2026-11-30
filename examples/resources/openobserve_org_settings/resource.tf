# Organization settings work on open-source and Enterprise servers;
# claim_parser_function needs Enterprise.
#
# Only the attributes set here are managed; every other setting keeps the
# value it has on the server. Destroying this resource changes nothing on the
# server.
resource "openobserve_org_settings" "this" {
  trace_id_field_name = "trace_id"
  span_id_field_name  = "span_id"
  scrape_interval     = 15

  enable_streaming_search = true
  max_series_per_query    = 50000

  # Open the tracing UI from any log record that has a trace_id.
  cross_links = [{
    name   = "Open trace"
    url    = "https://tracing.example.com/trace/{trace_id}"
    fields = ["trace_id"]
  }]
}
