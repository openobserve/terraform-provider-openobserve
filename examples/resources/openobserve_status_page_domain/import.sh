# Custom domains are imported as {org_id}/{status_page_id}/{domain_id}, or as
# {status_page_id}/{domain_id} in the provider's organization. The domain_id
# is in GET /api/{org_id}/status_pages/{status_page_id}/domains. A verified
# domain's TXT value is no longer returned, so txt_value is null after
# importing one.
terraform import openobserve_status_page_domain.status default/7533184452961239040/7533184453254840320
