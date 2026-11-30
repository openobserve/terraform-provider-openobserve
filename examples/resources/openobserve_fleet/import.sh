# Fleets are imported as {org_id}/{fleet_id}, or as a bare {fleet_id} in the
# provider's organization. The fleet_id is in GET /api/{org_id}/fleet/fleets.
# The built-in "default" fleet cannot be imported.
terraform import openobserve_fleet.edge default/7533184784491610112
