<!-- For references/errors.md. Part 1: a new "On-call" section after "IAM".
     Part 2: rows for the existing "Provider-side errors" table. -->

## On-call

| Message | Cause | Fix |
|---|---|---|
| A bare `404` on every `/oncall/` path | On-call is off: the routes are only mounted on Enterprise v1.2.0+ with `O2_ONCALL_ENABLED` (on by default). Open source answers the same | Enable it, or use an Enterprise server. The provider's diagnostic contains `requires OpenObserve Enterprise v1.2.0` (the exact title varies by resource) |
| `` `x` is not a user of this organization; add them to the org before putting them on call `` | A team member who is not a user of the org | Create the `openobserve_user` first and reference its `email` |
| `only members of this team can be on its rotations, and these people are not: ...; add them to the team first` | A `shift_rule.members` entry not on the team | Build `members` from `openobserve_oncall_team_member` resources so the membership is created first |
| `this team's escalation policy pages X, and the schedule being saved has no such rotation, so those rungs would page nobody; keep the rotation, or edit the policy first` | Removing or renaming a rotation the policy still pages. Terraform updates the schedule before the policy that references it. Also seen after a member was removed outside Terraform and the server dropped their emptied rotation | Two applies: drop it from the policy, then from the schedule |
| `` `x` is covering `rot` (cover `id`), and the schedule being saved has no such rotation ... delete the cover first `` | A current or upcoming override covers the rotation being dropped | Delete the override in the UI, or keep the rotation |
| `this escalation policy would page nobody at some of its levels: ...` | A `user_emails` entry not on the team, or a `destinations` entry that does not exist, is not an alert destination, or is Slack app or Jira | Reference member and destination resources |
| `Slack app destinations cannot receive on-call pages; use the team channel` | A Slack app destination on a policy or team channel | Use a webhook destination |
| `409` on a policy that pages on `slack` | The cluster's nodes run different versions | Retry once every node is upgraded |
| `` a team named `x` already exists `` (409) | Team names are unique per org, on create and on rename | Choose another name, or import the existing team |
| `` `x` is not a known IANA timezone `` | A team or schedule timezone the server cannot resolve | Use an IANA name such as `Europe/Berlin` |
| `` `x` is this organization's default on-call team, so deleting it would leave everything that does not route with nowhere to go; nominate a different default team first, or clear the setting `` (409) | Deleting or replacing the default team | Reference the team from `openobserve_oncall_routing_config` so Terraform clears it first; for a replace, nominate another team first |
| `x is the on-call team of N alerts (a, b); point them at another team first` (409) | Deleting or replacing a team that alerts name in `oncall_team`. Removing the attribute from an alert does not clear it | Set `oncall_team = ""` (or another team) on alerts you keep; reference the team's `id` so destroyed alerts go first |
| `` oncall_team `x` is not an on-call team in this organization `` | An alert's `oncall_team` names a team that does not exist here | Reference `openobserve_oncall_team.x.id`; `""` clears it |
| `x already owns this path` / `This team already owns this path` (409) | Another ownership rule already claims the exact same dimensions | One rule per path per org. Wildcards are compared as written |
| `` `x` is not a correlation field group in this org `` | An ownership dimension name that is not a field group. `service` is always accepted | Use a field group id the org has |

## Incident integrations

| Message | Cause | Fix |
|---|---|---|
| `Not Supported` (403) | Open source | Needs Enterprise v1.2.0+ |
| `External alert sources not enabled` (403) | Enterprise with `O2_INCIDENTS_ENABLED` off (the default) | Set `O2_INCIDENTS_ENABLED=true`. A refresh only warns and keeps state |
| `... already exists in org` (400) | Creating with a taken name | Names are unique per org; import the existing one |
| `500` with `UNIQUE constraint failed` / `Duplicate entry` | Renaming onto a taken name through the raw API | The provider checks before the PATCH and names the conflicting integration |

<!-- Part 2: append to the "Provider-side errors" table. These are the
     provider's plan-time titles for on-call refusals the server would make. -->

| Message fragment | Meaning |
|---|---|
| `Duplicate rotation id` | Two rotations of a schedule share an id, compared ignoring case. The server would say `` two rotations share the id `x` `` |
| `Ambiguous shift rules` | Two rules of one rotation can apply at once and neither outranks the other: same `priority` and same restrictions (even with disjoint `starts_at`/`ends_at`), or same priority, restriction count and `anchor` with windows that can overlap. Give one a higher priority |
| `Invalid shift length` | `shift_length` is not a positive Go duration. Days are not a unit: a week is `168h` |
| `Duplicate shift rule member` / `Shift rule ends before it starts` / `Empty restriction` | A person twice in one rule; `ends_at` not after `starts_at`; a restriction whose start equals its end |
| `Duplicate rung priority` / `Rungs out of order` / `Duplicate step delay` / `Steps out of order` | Rungs must ascend by priority and steps by `after_seconds`, one of each value |
| `Step pages nobody` / `Missing channels` | A step with no target; a rung with steps but no `channels` |
| `Channels need email` | `sms`, `voice` or `slack` without `email`. The server would say `` priority `P1` pages by SMS, voice or Slack, so it must also page by email `` |
| `Invalid dimension value` | An ownership value that is blank, padded, not lowercase, a bare `*`, or uses `*` anywhere but last |
| `Not one of the team's destinations` | `slack_same_room_destination` is not in the channel's `destinations` |
| `Destinations in config` / `Reserved name` | An incident integration with a `destinations` key in `config`, or named `default` |
| `OpenObserve refused to empty the on-call schedule` | Destroying a schedule saves it empty, and the policy or a cover still names a rotation. Change the policy or delete the cover first, or `terraform state rm` the schedule |
