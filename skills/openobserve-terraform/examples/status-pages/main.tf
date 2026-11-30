# A public status page built from synthetic checks.
#
# Requires OpenObserve v1.2.0 or later with ZO_SYNTHETICS_ENABLED=true (the
# default): status pages are part of synthetics, and without it their routes
# do not exist. Pages and components work on open source and Enterprise;
# logo_img, favicon_img and custom domains need Enterprise.
#
# The deployment needs at least one registered probe location: with none,
# every check is refused with `locations: at least one location is required`.
# A location no agent has checked in to accepts the checks, which then never
# run, so the page shows no data.
#
# Credentials come from the environment: OPENOBSERVE_ENDPOINT,
# OPENOBSERVE_USERNAME, OPENOBSERVE_PASSWORD, OPENOBSERVE_ORG_ID.

terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "~> 1.8"
    }
  }
}

provider "openobserve" {}

# Synthetic checks need a folder of their own type. An `alerts` folder fails
# with `FOREIGN KEY constraint failed (787)`.
resource "openobserve_folder" "checks" {
  name        = "tf_sk_status_checks"
  folder_type = "synthetics"
}

data "openobserve_synthetic_locations" "all" {}

resource "openobserve_synthetic" "home" {
  name      = "tf_sk_home"
  folder_id = openobserve_folder.checks.folder_id

  type   = "http"
  target = "https://example.com"

  frequency_type     = "minutes"
  frequency_interval = 5
  locations          = data.openobserve_synthetic_locations.all.names

  # Assertions are what make a run pass or fail. The server ignores keys it
  # does not know, so a made-up key such as `expect_status` asserts nothing.
  # Fields: status_code, body, response_time_ms. Operators: eq, ne, lt, gt,
  # contains, not_contains.
  config = jsonencode({
    method     = "GET"
    timeout_ms = 10000
    assertions = [
      { field = "status_code", operator = "eq", value = 200 },
    ]
  })
}

resource "openobserve_synthetic" "docs" {
  name      = "tf_sk_docs"
  folder_id = openobserve_folder.checks.folder_id

  type   = "http"
  target = "https://example.com/docs"

  frequency_type     = "minutes"
  frequency_interval = 5
  locations          = data.openobserve_synthetic_locations.all.names

  config = jsonencode({
    method     = "GET"
    timeout_ms = 10000
    assertions = [
      { field = "status_code", operator = "eq", value = 200 },
    ]
  })
}

resource "openobserve_status_page" "public" {
  name        = "tf_sk Example status"
  description = "Live status of the example.com services."

  # draft (default, signed-in users only), public, or password. The first
  # time a page leaves draft, the server starts its uptime history.
  visibility = "public"

  brand_name   = "Example"
  accent_color = "#2563EB"

  # Open an incident after 3 failed runs of a check, close it after 2 passes.
  confirm_failures = 3
  confirm_recovery = 2

  # confirm_after_secs is deliberately left out. Once set, the server cannot
  # unset it: removing it from the configuration keeps the stored value.

  # Components are managed as a whole and in this order. One added in the UI
  # is removed on the next apply. A component keeps its id, and its uptime
  # history, only while its name stays the same: renaming one starts it over.
  component {
    name      = "Website"
    check_ids = [openobserve_synthetic.home.synthetic_id]
  }

  component {
    name        = "Documentation"
    description = "example.com/docs"
    check_ids   = [openobserve_synthetic.docs.synthetic_id]
  }
}

output "status_page_url" {
  description = "Built from the provider endpoint: {endpoint}/status/{slug}."
  value       = openobserve_status_page.public.public_url
}

output "import_id" {
  value = openobserve_status_page.public.id
}
