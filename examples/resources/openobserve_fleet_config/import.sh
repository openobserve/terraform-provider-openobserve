# Fleet configurations are imported as {org_id}/{config_id}, or as a bare
# {config_id} in the provider's organization. The import reads the latest
# published version's YAML and message.
terraform import openobserve_fleet_config.otlp_gateway default/otlp-gateway
