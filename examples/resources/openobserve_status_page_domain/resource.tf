# Custom domains need OpenObserve Enterprise v1.2.0 or later with synthetics
# enabled (ZO_SYNTHETICS_ENABLED=true, the default).

resource "openobserve_status_page" "public" {
  name       = "Example status"
  visibility = "public"
}

# Serve the page on status.example.com. The server checks the TXT record in
# the background; the page is served on the domain once it is verified.
resource "openobserve_status_page_domain" "status" {
  status_page_id = openobserve_status_page.public.status_page_id
  domain         = "status.example.com"
}

# Publish the ownership record with your DNS provider, for example:
#
# resource "aws_route53_record" "o2_verify" {
#   zone_id = var.zone_id
#   name    = openobserve_status_page_domain.status.txt_name
#   type    = "TXT"
#   ttl     = 300
#   records = [openobserve_status_page_domain.status.txt_value]
# }

output "verification_record" {
  value = {
    name  = openobserve_status_page_domain.status.txt_name
    value = openobserve_status_page_domain.status.txt_value
    state = openobserve_status_page_domain.status.verification_state
  }
}
