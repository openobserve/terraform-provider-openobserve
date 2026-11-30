# Downtimes: maintenance windows that mute alerts, anomaly detections and
# synthetics checks, and correct SLOs.
#
# Needs OpenObserve Enterprise v1.2.0-rc1 or later, and provider 1.6.0 or later.
#
# Credentials come from the environment:
#   OPENOBSERVE_ENDPOINT, OPENOBSERVE_USERNAME, OPENOBSERVE_PASSWORD, OPENOBSERVE_ORG_ID

terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "~> 1.8"
    }
  }
}

provider "openobserve" {}

# A window must still lie ahead when it is saved ("The end time is in the
# past"), unless it has an SLO target, which may correct the past. Move this
# forward if the date has passed.
variable "window_start" {
  type    = string
  default = "2027-03-06T22:00:00Z"
}

# Downtimes have their own folder type.
resource "openobserve_folder" "maintenance" {
  folder_type = "downtimes"
  name        = "Maintenance"
}

# The alerts (and SLOs, which live in alert folders) the downtimes cover.
resource "openobserve_folder" "checkout" {
  folder_type = "alerts"
  name        = "Downtime Examples"
}

resource "openobserve_stream" "app_logs" {
  name        = "downtime_example_logs"
  stream_type = "logs"
}

resource "openobserve_alert_template" "webhook" {
  name = "downtime_example_template"
  type = "http"
  body = jsonencode({ text = "{alert_name}" })
}

resource "openobserve_alert_destination" "oncall" {
  name     = "downtime_example_dest"
  type     = "http"
  url      = "https://example.com/hook"
  method   = "post"
  template = openobserve_alert_template.webhook.name
}

resource "openobserve_alert" "checkout_errors" {
  name         = "downtime-example-checkout-errors"
  folder_id    = openobserve_folder.checkout.folder_id
  destinations = [openobserve_alert_destination.oncall.name]
  stream_type  = "logs"
  stream_name  = openobserve_stream.app_logs.name

  query_condition {
    type = "sql"
    sql  = "SELECT count(_timestamp) AS total FROM \"downtime_example_logs\" WHERE level = 'error'"
  }

  trigger_condition {
    period    = 10
    operator  = ">="
    threshold = 1
    frequency = 5
  }
}

# --- One-time: from starts_at to ends_at (1 minute to 7 days) ---------------

resource "openobserve_downtime" "db_upgrade" {
  name        = "Checkout DB upgrade"
  folder_id   = openobserve_folder.maintenance.folder_id
  reason      = "Postgres upgrade, CHG-1234"
  show_banner = true

  # Narrows every module but synthetics. Keys must be semantic field groups of
  # the organization (`service`, `environment`, `k8s-namespace`, ...), and
  # every branch needs an `=` pair. Values are stored lowercased.
  condition = jsonencode({
    type     = "pair"
    key      = "service"
    operator = "="
    value    = "checkout"
  })

  # One target block per module.
  target {
    module        = "alerts"
    ids           = [openobserve_alert.checkout_errors.alert_id]
    incident_mode = "none" # open no incident at all; "muted" (default) records it as muted
  }

  schedule {
    starts_at = var.window_start
    ends_at   = timeadd(var.window_start, "3h")
  }

  # Announced to alert destinations. Omit the block to announce nothing.
  notifications {
    destinations = [openobserve_alert_destination.oncall.name]
    events       = ["started", "ending_soon", "ended"]
    # ending_soon_lead_secs defaults to 600
  }
}

# --- Recurring: a window of duration_secs at start_time_local in timezone ----

resource "openobserve_downtime" "weekend_batch" {
  name        = "Weekend batch jobs"
  folder_id   = openobserve_folder.maintenance.folder_id
  show_banner = false

  # Synthetics checks narrow by tag (lowercase). On v1.2.0 only synthetics
  # targets take tags; later releases accept them on alerts too.
  target {
    module = "synthetics"
    tags   = ["batch"]
  }

  # SLOs in this alert folder count the window as good minutes. A downtime
  # that has already corrected SLO slices cannot be deleted; destroying it
  # cancels it and leaves it to the server's retention, with a warning.
  target {
    module     = "slos"
    folder_ids = [openobserve_folder.checkout.folder_id]
    slo_mode   = "count_as_good"
  }

  schedule {
    repeat           = "weekly"
    weekdays         = [6, 7] # 1 = Monday ... 7 = Sunday
    starts_at        = var.window_start
    timezone         = "Europe/Berlin"
    start_time_local = "02:00"
    duration_secs    = 3600
  }
}

output "downtimes" {
  value = {
    db_upgrade    = { id = openobserve_downtime.db_upgrade.downtime_id, status = openobserve_downtime.db_upgrade.status }
    weekend_batch = { id = openobserve_downtime.weekend_batch.downtime_id, status = openobserve_downtime.weekend_batch.status }
  }
}
