# Fleet configurations need OpenObserve Enterprise v1.2.0 or later, with
# fleet management enabled (on by default; O2_FLEET_ENABLED=false turns it off).

# A collector configuration that receives OTLP and sends logs and traces to
# OpenObserve. Each change to yaml publishes a new version; deploying a
# version to a fleet is a rollout started in the Fleet UI.
resource "openobserve_fleet_config" "otlp_gateway" {
  config_id   = "otlp-gateway"
  description = "OTLP in, OpenObserve out"
  message     = "Batch before export"

  yaml = <<-EOT
    receivers:
      otlp:
        protocols:
          grpc:
            endpoint: 0.0.0.0:4317
          http:
            endpoint: 0.0.0.0:4318
    processors:
      batch: {}
    exporters:
      otlphttp:
        endpoint: https://openobserve.example.com/api/default
    service:
      pipelines:
        logs:
          receivers: [otlp]
          processors: [batch]
          exporters: [otlphttp]
        traces:
          receivers: [otlp]
          processors: [batch]
          exporters: [otlphttp]
  EOT
}

# Or keep the YAML in its own file.
# resource "openobserve_fleet_config" "node" {
#   config_id = "node"
#   yaml      = file("${path.module}/collectors/node.yaml")
# }
