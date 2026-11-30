# Scheduled dashboard reports work on the open-source and Enterprise editions,
# OpenObserve v1.2.0 or later. The server needs a report server
# (ZO_REPORT_SERVER_URL, set by default) to render them, and SMTP to email them.

resource "openobserve_folder" "reports" {
  name        = "Team reports"
  folder_type = "reports"
}

resource "openobserve_folder" "dashboards" {
  name        = "Checkout"
  folder_type = "dashboards"
}

resource "openobserve_dashboard" "checkout" {
  folder_id = openobserve_folder.dashboards.folder_id
  dashboard_json = jsonencode({
    version     = 8
    title       = "Checkout overview"
    description = ""
    tabs        = [{ tabId = "default", name = "Overview", panels = [] }]
    variables   = { list = [] }
  })
}

# Email the checkout dashboard as a PDF every Monday morning, covering the
# past week. Write `start` in UTC (Z) so an imported report plans no change.
resource "openobserve_report" "weekly_checkout" {
  name      = "weekly-checkout"
  folder_id = openobserve_folder.reports.folder_id
  title     = "Checkout: last week"
  message   = "The checkout dashboard for the past seven days."
  start     = "2027-01-04T08:00:00Z"
  emails    = ["checkout-team@example.com", "oncall@example.com"]

  frequency {
    type = "weeks"
  }

  dashboard {
    dashboard_id = openobserve_dashboard.checkout.dashboard_id
    folder_id    = openobserve_dashboard.checkout.folder_id
    tabs         = ["default"]
    period       = "1w"

    variable {
      key   = "region"
      value = "eu-west-1"
    }
  }
}

# A cache-only report: no emails, so it only renders the dashboard, here at
# 07:00 Berlin time on weekdays, to keep its cache warm.
resource "openobserve_report" "warm_cache" {
  name     = "warm-checkout-cache"
  start    = "2027-01-01T00:00:00Z"
  timezone = "Europe/Berlin"

  frequency {
    type = "cron"
    cron = "0 0 7 * * MON-FRI"
  }

  dashboard {
    dashboard_id      = openobserve_dashboard.checkout.dashboard_id
    folder_id         = openobserve_dashboard.checkout.folder_id
    tabs              = ["default"]
    period            = "1d"
    report_type       = "png"
    attachment_width  = 1600
    attachment_height = 900
  }
}
