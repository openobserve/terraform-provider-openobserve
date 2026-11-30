# On-call schedule presets need OpenObserve Enterprise v1.2.0 or later, with
# on-call enabled.

data "openobserve_oncall_schedule_presets" "all" {}

# The preset ids and what each one builds.
output "oncall_schedule_presets" {
  value = {
    for p in data.openobserve_oncall_schedule_presets.all.presets :
    p.id => {
      name   = p.name
      layers = p.layers
      fields = [for i in jsondecode(p.inputs) : i.field]
    }
  }
}
