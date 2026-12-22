# Status pages need OpenObserve v1.1.0 or later with synthetics enabled
# (ZO_SYNTHETICS_ENABLED=true, the default since v1.2.0-rc1). logo_img and
# favicon_img need Enterprise.

resource "openobserve_synthetic" "api" {
  name               = "api_health"
  type               = "http"
  target             = "https://api.example.com/health"
  frequency_type     = "minutes"
  frequency_interval = 5
  locations          = data.openobserve_synthetic_locations.all.names
}

resource "openobserve_synthetic" "web" {
  name               = "web_home"
  type               = "http"
  target             = "https://www.example.com/"
  frequency_type     = "minutes"
  frequency_interval = 5
  locations          = data.openobserve_synthetic_locations.all.names
}

data "openobserve_synthetic_locations" "all" {}

# A public page with two components. Each component shows the worst status
# of its checks.
resource "openobserve_status_page" "public" {
  name        = "Example status"
  description = "Live status of the Example services."
  visibility  = "public"
  noindex     = false

  brand_name   = "Example"
  accent_color = "#2563EB"

  # Open an incident after 3 failed runs, or after 5 minutes of failing.
  confirm_failures   = 3
  confirm_after_secs = 300

  component {
    name      = "API"
    check_ids = [openobserve_synthetic.api.synthetic_id]
  }

  component {
    name        = "Website"
    description = "www.example.com"
    check_ids   = [openobserve_synthetic.web.synthetic_id]
  }
}

variable "partner_status_password" {
  type      = string
  sensitive = true
}

# A page only partners can open, with the password they are given.
resource "openobserve_status_page" "partners" {
  name       = "Partner API status"
  visibility = "password"
  password   = var.partner_status_password

  component {
    name      = "Partner API"
    check_ids = [openobserve_synthetic.api.synthetic_id]
  }
}

output "status_page_url" {
  value = openobserve_status_page.public.public_url
}
