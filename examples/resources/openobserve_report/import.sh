# Reports are imported as {org_id}/{report_id}, or as a bare {report_id} in
# the provider's organization. The report_id is in GET /api/v2/{org_id}/reports.
terraform import openobserve_report.weekly_checkout default/3Mpd1xW9rPHm0RuCIQQiukmZH6y

# `start` is read back in UTC, such as "2027-01-04T08:00:00Z". A configuration
# that writes the same instant with an offset plans an update that changes
# nothing on the server but reschedules the report.
