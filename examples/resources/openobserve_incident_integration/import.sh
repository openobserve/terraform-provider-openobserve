# Incident integrations are imported as {org_id}/{integration_id}, or as a
# bare {integration_id} in the provider's organization. The integration_id is
# the `id` in GET /api/v2/{org_id}/incidents/integrations. The built-in
# `default` integration cannot be imported. A token_rotation_trigger in the
# configuration is only recorded by the first apply after an import; changing
# it after that rotates the token.
terraform import openobserve_incident_integration.grafana default/3Mpd5JHco6brmK3yxNOlRM52l9e
