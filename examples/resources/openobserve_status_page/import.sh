# Status pages are imported as {org_id}/{status_page_id}, or as a bare
# {status_page_id} in the provider's organization. The ID is in
# GET /api/{org_id}/status_pages. The password is never returned by the
# server, so set it in the configuration; the next apply sets it again.
terraform import openobserve_status_page.public default/7533184452961239040
