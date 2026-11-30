# Incident integrations are imported as {org_id}/{integration_id}, or as a
# bare {integration_id} in the provider's organization. The integration_id is
# the `id` in GET /api/v2/{org_id}/incidents/integrations. The built-in
# `default` integration cannot be imported. Setting token_rotation_trigger in
# the configuration of an imported integration rotates its token on the next
# apply.
terraform import openobserve_incident_integration.grafana default/3Mpd5JHco6brmK3yxNOlRM52l9e
