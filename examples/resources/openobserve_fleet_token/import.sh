# Enrollment tokens are imported as {org_id}/{token_id}, or as a bare
# {token_id} in the provider's organization. The token_id is in
# GET /api/{org_id}/fleet/tokens. The secret is imported when the provider's
# user may change the token's fleet. A revoked token cannot be imported.
terraform import openobserve_fleet_token.edge_helm default/3MpdCIxaLtg0IChRs5HDXzp2fGe
