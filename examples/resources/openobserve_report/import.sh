# Reports are imported as {org_id}/{report_id}, or as a bare {report_id} in
# the provider's organization. The report_id is in GET /api/v2/{org_id}/reports.
terraform import openobserve_report.weekly_checkout default/3Mpd1xW9rPHm0RuCIQQiukmZH6y

# `start` is read back in UTC, such as "2027-01-04T08:00:00Z". A configuration
# that writes the same instant with an offset plans an update that changes
# nothing on the server but reschedules the report.
#
# Dashboards are read back in the order the server returns them, normally the
# order they were saved in. Write the `dashboard` blocks in that order too:
# a different order plans an update, and every update reschedules the report.
