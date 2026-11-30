<!-- For references/import-and-drift.md. Six insertions, marked below. -->

<!-- 1. Append to the import block in section 1: -->

```bash
terraform import openobserve_oncall_team.example               default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import 'openobserve_oncall_team_member.example["a"]' default/3MpcrdSzvKviUkIk0KX0Upoo7i4/alice@example.com
terraform import openobserve_oncall_schedule.example           default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_escalation_policy.example  default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_team_channel.example       default/3MpcrdSzvKviUkIk0KX0Upoo7i4
terraform import openobserve_oncall_ownership_rule.example     default/3Mpcrei14n7jrFTTf3ELANd3zEs
terraform import openobserve_oncall_routing_config.example     default
terraform import openobserve_incident_integration.example      default/3Mpd5JHco6brmK3yxNOlRM52l9e
```

<!-- 2. After the paragraph about functions and pipeline destinations in section 1: -->

On-call is addressed by **team**. The schedule, escalation policy and channel
are singletons of a team, so all three import by the team's id, and a member
by `{team_id}/{email}` (any case; the server stores it lowercased). Team, rule
and integration ids are KSUIDs, and every ID except the routing config's may
drop the leading `{org_id}/` for the provider's organization.
The routing config imports by the organization alone. Three imports can fail
on a healthy server: a schedule for a team that has none yet, a team channel
while the team still uses its policy's destinations, and the routing config
while no default team is set. In each case create the resource instead. The
built-in `default` incident integration, and one that keeps its destinations
in `config.destinations`, cannot be imported.

<!-- 3. In section 2, add to the HCL block: -->

```hcl
data "openobserve_oncall_teams" "all" {}

output "oncall_team_ids" {
  value = { for t in data.openobserve_oncall_teams.all.teams : t.name => t.id }
}
```

<!-- Ownership rule ids come from GET /api/{org}/oncall/ownership, and
     integration ids from GET /api/v2/{org}/incidents/integrations; neither
     has a data source. -->

<!-- 4. In section 3, after the composite expression paragraph: -->

On-call has three expected first-plan diffs after import, all in-place and
none changing the server. A schedule reads its `anchor`s back in UTC, so a
configuration written with an offset updates once. A member imported with an
email in a different case updates once, and is never replaced. An incident
integration's `token_rotation_trigger` is only recorded by the first apply
after import; changing it after that rotates the token. Verified live across
all eight on-call resources: those three updates, one apply, then a clean plan.

<!-- 5. Add rows to the adoption table in section 4: -->

| Resource | Adoption behaviour |
|---|---|
| `openobserve_oncall_schedule` | A team has one schedule. Create replaces it, including the `Primary` and `Secondary` rotations the server generates when members join |
| `openobserve_oncall_escalation_policy` | The server creates the policy with the team. Create overwrites it; destroy resets it to the whole-team ladder |
| `openobserve_oncall_team_channel` | Create overwrites the team's channel; destroy returns the team to its policy's destinations |
| `openobserve_oncall_routing_config` | Org-wide. Create overwrites any default team; destroy clears it rather than restoring the previous one |

<!-- 6. In section 7, a new numbered item 5 after "A field the server rewrites",
     renumbering "A stale local metastore" to 6: -->

5. **On-call state the server rewrites.** Adding or removing a team member
re-slots people into rotations (a generated `Primary`/`Secondary` for a team
with none, an append for a team still on simple rotations, removal from every
rule on leaving), and a policy whose ladder is still the server's generated
shape is regenerated whenever the rotations change. Each shows as a diff the
next apply undoes. Put every member on a rotation in
`openobserve_oncall_schedule`, build `members` from the member resources, and
write a ladder of your own; see `references/oncall.md`.
