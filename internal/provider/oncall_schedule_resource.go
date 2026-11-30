package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var (
	_ resource.Resource                   = &OncallScheduleResource{}
	_ resource.ResourceWithConfigure      = &OncallScheduleResource{}
	_ resource.ResourceWithImportState    = &OncallScheduleResource{}
	_ resource.ResourceWithValidateConfig = &OncallScheduleResource{}
	_ resource.ResourceWithModifyPlan     = &OncallScheduleResource{}
)

// The server's limits on a schedule (src/config/src/meta/oncall/rotation.rs).
const (
	oncallRotationMaxNameChars = 64
	oncallMinutesPerDay        = 1440
	oncallDefaultShiftRuleName = "Base"
)

var (
	// oncallWeekdays are the day names, in the server's order: 0 is Monday.
	oncallWeekdays          = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	oncallStartTimeRE       = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	oncallEndTimeRE         = regexp.MustCompile(`^(([01][0-9]|2[0-3]):[0-5][0-9]|24:00)$`)
	oncallRestrictionAttrTy = map[string]attr.Type{
		"days":       types.SetType{ElemType: types.StringType},
		"start_time": types.StringType,
		"end_time":   types.StringType,
	}
	oncallShiftRuleAttrTy = map[string]attr.Type{
		"name":         types.StringType,
		"members":      types.ListType{ElemType: types.StringType},
		"shift_length": types.StringType,
		"anchor":       types.StringType,
		"priority":     types.Int64Type,
		"starts_at":    types.StringType,
		"ends_at":      types.StringType,
		"restriction":  types.ListType{ElemType: types.ObjectType{AttrTypes: oncallRestrictionAttrTy}},
	}
	oncallRotationAttrTy = map[string]attr.Type{
		"id":         types.StringType,
		"name":       types.StringType,
		"shift_rule": types.ListType{ElemType: types.ObjectType{AttrTypes: oncallShiftRuleAttrTy}},
	}
)

// NewOncallScheduleResource returns a factory for the openobserve_oncall_schedule resource.
func NewOncallScheduleResource() resource.Resource {
	return &OncallScheduleResource{}
}

// OncallScheduleResource manages an on-call team's schedule.
type OncallScheduleResource struct {
	client *Client
}

// OncallScheduleResourceModel holds the Terraform state for a schedule.
type OncallScheduleResourceModel struct {
	ID        types.String `tfsdk:"id"`
	OrgID     types.String `tfsdk:"org_id"`
	TeamID    types.String `tfsdk:"team_id"`
	Timezone  types.String `tfsdk:"timezone"`
	Rotations types.List   `tfsdk:"rotation"`
}

// oncallRotationModel is one rotation block.
type oncallRotationModel struct {
	ID         types.String `tfsdk:"id"`
	Name       types.String `tfsdk:"name"`
	ShiftRules types.List   `tfsdk:"shift_rule"`
}

// oncallShiftRuleModel is one shift_rule block.
type oncallShiftRuleModel struct {
	Name         types.String `tfsdk:"name"`
	Members      types.List   `tfsdk:"members"`
	ShiftLength  types.String `tfsdk:"shift_length"`
	Anchor       types.String `tfsdk:"anchor"`
	Priority     types.Int64  `tfsdk:"priority"`
	StartsAt     types.String `tfsdk:"starts_at"`
	EndsAt       types.String `tfsdk:"ends_at"`
	Restrictions types.List   `tfsdk:"restriction"`
}

// oncallRestrictionModel is one restriction block.
type oncallRestrictionModel struct {
	Days      types.Set    `tfsdk:"days"`
	StartTime types.String `tfsdk:"start_time"`
	EndTime   types.String `tfsdk:"end_time"`
}

func (r *OncallScheduleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_schedule"
}

func (r *OncallScheduleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the schedule of an OpenObserve on-call team: its rotations, and in each rotation the " +
			"shift rules that say who is on call when.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with on-call enabled** (the default; " +
			"`O2_ONCALL_ENABLED=false` turns it off).\n\n" +
			"A team has exactly one schedule, so this resource is a singleton per team: creating it replaces " +
			"whatever schedule the team has, including the `Primary` and `Secondary` rotations the server " +
			"generates when the first members join, and every apply sends the whole schedule. Destroying it " +
			"saves an empty schedule (no rotations); the server generates a default rotation again the next time " +
			"a member is added to the team.\n\n" +
			"Every member of a shift rule must already be a member of the team: reference " +
			"`openobserve_oncall_team_member` resources so Terraform adds them first. The server refuses a " +
			"schedule that drops a rotation a hand-edited escalation policy or a current or upcoming cover " +
			"still names. " +
			"An escalation policy the server generated itself is rewritten to page the new rotations instead; " +
			"one set through the API or Terraform counts as hand-edited. Because a policy that references this " +
			"schedule is updated after it, removing or renaming a rotation the policy pages takes two applies: " +
			"first take it out of the policy, then out of the schedule.\n\n" +
			"Team membership changes the schedule outside Terraform, which shows as a diff on the next plan that " +
			"the next apply undoes: adding a member to a team with no rotations makes the server generate a " +
			"`Primary` rotation (and with two or more members a `Secondary`); adding one who is on no rotation " +
			"while every rotation has a single unrestricted, priority-0 shift rule appends them to each rotation " +
			"and re-anchors it; and removing a member takes them off every shift rule, re-anchors the rules they " +
			"were on, and drops rules and rotations left with nobody. Put every team member on a rotation to keep " +
			"the two in step.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The team ID, the same as `team_id`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"org_id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Organization identifier. Defaults to the provider's `org_id`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"team_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the on-call team, such as `openobserve_oncall_team.x.id`. Changing it replaces the resource.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"timezone": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "IANA timezone the shift rules are read in, such as `Europe/Berlin`: handovers keep their " +
					"local wall-clock time across daylight saving changes, and restrictions are local times. Leave it " +
					"unset to follow the team's timezone: an update leaves it out so the server applies the team's (the " +
					"plan shows it as known after apply), and when the team's " +
					"timezone changes the server moves a schedule that was in the old one along with it. A timezone set " +
					"here that differs from the team's stays put when the team's changes; one equal to the team's " +
					"old timezone is moved by the server too, which shows as a diff that the next apply undoes.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
		},
		Blocks: map[string]schema.Block{
			"rotation": schema.ListNestedBlock{
				Description: "A rotation: one position that resolves to exactly one person at any instant (two people " +
					"on call at once is two rotations). Order matters: when the server generated the team's " +
					"escalation policy, it pages the first rotation as primary and the second as secondary. With " +
					"no `rotation` block the team's schedule is empty and pages nobody by rotation, until the server " +
					"generates a default rotation when a member is next added to the team.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Required: true,
							Description: "Stable identifier you choose, such as `primary`. Escalation policies " +
								"name rotations by this id, so changing it is like removing the rotation and adding " +
								"another: the server refuses it while a hand-edited escalation policy (including one " +
								"managed by Terraform) still names the old id. Unique within the schedule, ignoring case.",
							Validators: []validator.String{
								stringvalidator.LengthAtLeast(1),
								stringvalidator.RegexMatches(regexp.MustCompile(`^\S(.*\S)?$`),
									"must not be blank or start or end with whitespace"),
							},
						},
						"name": schema.StringAttribute{
							Required:    true,
							Description: "Name shown on pages and in the UI, at most 64 characters.",
							Validators: []validator.String{
								stringvalidator.UTF8LengthBetween(1, oncallRotationMaxNameChars),
								oncallNotBlankValidator{},
							},
						},
					},
					Blocks: map[string]schema.Block{
						"shift_rule": oncallShiftRuleBlock(),
					},
				},
			},
		},
	}
}

func oncallShiftRuleBlock() schema.ListNestedBlock {
	return schema.ListNestedBlock{
		Description: "A shift rule: who rotates through the position, and when. At least one per rotation. When " +
			"several rules apply at an instant, the highest `priority` wins, so a follow-the-sun rotation is one " +
			"rule per region, each restricted to that region's hours, over an unrestricted catch-all with a lower " +
			"priority. The server refuses two rules of one rotation with the same priority and the same " +
			"restrictions (even when `starts_at` and `ends_at` keep them apart, so give a successor to a retired " +
			"rule a different priority), and two with the same priority, the same number of restrictions and the " +
			"same `anchor` that can apply at the same time; the plan checks both.",
		Validators: []validator.List{listvalidator.IsRequired(), listvalidator.SizeAtLeast(1)},
		NestedObject: schema.NestedBlockObject{
			Attributes: map[string]schema.Attribute{
				"name": schema.StringAttribute{
					Optional:    true,
					Computed:    true,
					Default:     stringdefault.StaticString(oncallDefaultShiftRuleName),
					Description: "Name shown on the calendar. Defaults to `Base`.",
					Validators:  []validator.String{oncallNotBlankValidator{}},
				},
				"members": schema.ListAttribute{
					ElementType: types.StringType,
					Required:    true,
					Description: "Emails of the people on the rule, in handover order: `members[0]` holds the shift " +
						"that starts at `anchor`, the next one the shift after, and so on. Each must already be a " +
						"member of the team, and appear once (ignoring case). The server stores them as written.",
					Validators: []validator.List{
						listvalidator.SizeAtLeast(1),
						listvalidator.ValueStringsAre(oncallNotBlankValidator{}),
					},
				},
				"shift_length": schema.StringAttribute{
					Required: true,
					Description: "How long one shift lasts, as a Go duration such as `168h` (a week), `24h` or " +
						"`12h30m`. Days are not a unit: write `168h`, not `7d`. Counted on the local wall clock, so a " +
						"shift that spans a daylight saving change is an hour shorter or longer. Stored in " +
						"microseconds; an imported schedule shows it in the largest whole unit, such as `168h` or `90m`.",
					Validators: []validator.String{oncallDurationValidator{}},
				},
				"anchor": schema.StringAttribute{
					Required: true,
					Description: "RFC 3339 instant at which `members[0]`'s shift begins, such as " +
						"`2026-01-05T09:00:00+01:00`. Every handover falls a whole number of shifts before or after " +
						"it on the local wall clock (so with a whole number of days per shift, always at the same local " +
						"time), and it may be in the past or the future. Any spelling of the same " +
						"instant is kept, but an imported schedule shows it in UTC, so a configuration written with " +
						"an offset plans one update after an import, which changes nothing on the server.",
					Validators: []validator.String{rfc3339Validator{}},
				},
				"priority": schema.Int64Attribute{
					Optional:    true,
					Computed:    true,
					Default:     int64default.StaticInt64(0),
					Description: "Higher wins when two rules of the rotation apply at the same instant. Defaults to 0.",
					Validators:  []validator.Int64{int64validator.Between(-2147483648, 2147483647)},
				},
				"starts_at": schema.StringAttribute{
					Optional:    true,
					Description: "RFC 3339 instant before which the rule does not apply. Unset means it always has.",
					Validators:  []validator.String{rfc3339Validator{}},
				},
				"ends_at": schema.StringAttribute{
					Optional: true,
					Description: "RFC 3339 instant from which the rule no longer applies; how a rule is retired " +
						"while keeping the record of who covered those hours. Must be after `starts_at`.",
					Validators: []validator.String{rfc3339Validator{}},
				},
			},
			Blocks: map[string]schema.Block{
				"restriction": schema.ListNestedBlock{
					Description: "A window of local time in which the rule applies; several are combined with OR. " +
						"With no `restriction` block the rule applies at every hour.",
					NestedObject: schema.NestedBlockObject{
						Attributes: map[string]schema.Attribute{
							"days": schema.SetAttribute{
								ElementType: types.StringType,
								Optional:    true,
								Description: "Days the window starts on: `mon`, `tue`, `wed`, `thu`, `fri`, `sat`, " +
									"`sun`. Unset means every day. A window that wraps midnight belongs to the day " +
									"it starts on, so `days = [\"fri\"]` with 22:00-06:00 covers Friday night into " +
									"Saturday morning.",
								Validators: []validator.Set{
									setvalidator.SizeAtLeast(1),
									setvalidator.ValueStringsAre(stringvalidator.OneOf(oncallWeekdays...)),
								},
							},
							"start_time": schema.StringAttribute{
								Required:    true,
								Description: "Local time the window starts, `HH:MM` from `00:00` to `23:59`, inclusive.",
								Validators: []validator.String{stringvalidator.RegexMatches(oncallStartTimeRE,
									"must be a time of day as HH:MM, from 00:00 to 23:59")},
							},
							"end_time": schema.StringAttribute{
								Required: true,
								Description: "Local time the window ends, `HH:MM` from `00:00` to `24:00`, exclusive. " +
									"Earlier than `start_time` means the window wraps midnight (a 22:00-06:00 " +
									"night shift); equal to it is refused, since the window would cover nothing.",
								Validators: []validator.String{stringvalidator.RegexMatches(oncallEndTimeRE,
									"must be a time of day as HH:MM, from 00:00 to 24:00")},
							},
						},
					},
				},
			},
		},
	}
}

func (r *OncallScheduleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

func (r *OncallScheduleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config OncallScheduleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateOncallSchedule(ctx, &config, &resp.Diagnostics)
}

// validateOncallSchedule refuses in plan what the server would refuse on
// apply, for the parts of the configuration that are known.
func validateOncallSchedule(ctx context.Context, config *OncallScheduleResourceModel, diags *diag.Diagnostics) {
	rotations := oncallKnownObjects[oncallRotationModel](ctx, config.Rotations, diags)
	seenIDs := map[string]string{}
	for i, rot := range rotations {
		if rot == nil {
			continue
		}
		rotPath := path.Root("rotation").AtListIndex(i)
		if knownAndSet(rot.ID) {
			key := oncallASCIILower(strings.TrimSpace(rot.ID.ValueString()))
			if first, dup := seenIDs[key]; dup {
				diags.AddAttributeError(rotPath.AtName("id"), "Duplicate rotation id",
					fmt.Sprintf("Rotation id %q is already used by rotation %q (ids are compared ignoring case). "+
						"Escalation policies name rotations by id, so each must be unique.", rot.ID.ValueString(), first))
			} else {
				seenIDs[key] = rot.ID.ValueString()
			}
		}
		rules := oncallKnownObjects[oncallShiftRuleModel](ctx, rot.ShiftRules, diags)
		specs := make([]*oncallRuleSpec, len(rules))
		for j, rule := range rules {
			if rule == nil {
				continue
			}
			specs[j] = validateOncallShiftRule(ctx, rotPath.AtName("shift_rule").AtListIndex(j), rule, diags)
		}
		validateOncallRuleTies(rot.Name.ValueString(), rotPath, specs, diags)
	}
}

// oncallASCIILower lowercases ASCII letters only, as the server's
// to_ascii_lowercase does when it compares rotation ids and members.
func oncallASCIILower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// oncallRuleSpec is a shift rule's precedence inputs, when all are known.
type oncallRuleSpec struct {
	name         string
	priority     int64
	anchor       int64
	startsAt     *int64
	endsAt       *int64
	restrictions []OncallTimeWindowAPI
}

// validateOncallShiftRule checks one rule and returns its precedence inputs
// when they are all known.
func validateOncallShiftRule(ctx context.Context, p path.Path, rule *oncallShiftRuleModel, diags *diag.Diagnostics) *oncallRuleSpec {
	if knownAndSet(rule.Members) {
		seen := map[string]bool{}
		for k, el := range rule.Members.Elements() {
			s, ok := el.(types.String)
			if !ok || !knownAndSet(s) {
				continue
			}
			key := oncallASCIILower(s.ValueString())
			if seen[key] {
				diags.AddAttributeError(p.AtName("members").AtListIndex(k), "Duplicate shift rule member",
					fmt.Sprintf("%q is already a member of this shift rule (compared ignoring case). Each person "+
						"may appear once in a rule, or they would hold twice the shifts.", s.ValueString()))
			}
			seen[key] = true
		}
	}
	startsAt, startsOK := parseRFC3339(rule.StartsAt)
	endsAt, endsOK := parseRFC3339(rule.EndsAt)
	if startsOK && endsOK && endsAt.UnixMicro() <= startsAt.UnixMicro() {
		diags.AddAttributeError(p.AtName("ends_at"), "Shift rule ends before it starts",
			"`ends_at` must be after `starts_at`, or the rule would apply at no instant at all.")
	}

	// In configuration an omitted name or priority is null; the defaults apply.
	spec := &oncallRuleSpec{name: oncallDefaultShiftRuleName, priority: rule.Priority.ValueInt64()}
	if knownAndSet(rule.Name) {
		spec.name = rule.Name.ValueString()
	}
	complete := !rule.Name.IsUnknown() && !rule.Priority.IsUnknown() && !rule.Restrictions.IsUnknown() &&
		!rule.StartsAt.IsUnknown() && !rule.EndsAt.IsUnknown()
	if anchor, ok := parseRFC3339(rule.Anchor); ok {
		spec.anchor = anchor.UnixMicro()
	} else {
		complete = false
	}
	if startsOK {
		v := startsAt.UnixMicro()
		spec.startsAt = &v
	}
	if endsOK {
		v := endsAt.UnixMicro()
		spec.endsAt = &v
	}

	restrictions := oncallKnownObjects[oncallRestrictionModel](ctx, rule.Restrictions, diags)
	for k, res := range restrictions {
		if res == nil {
			complete = false
			continue
		}
		start, startOK := parseOncallClock(res.StartTime)
		end, endOK := parseOncallClock(res.EndTime)
		if startOK && endOK && start == end {
			diags.AddAttributeError(p.AtName("restriction").AtListIndex(k).AtName("end_time"), "Empty restriction",
				fmt.Sprintf("`start_time` and `end_time` are both %s, so the window covers no instant at all. For "+
					"a whole day, use `start_time = \"00:00\"` and `end_time = \"24:00\"`, or leave the restriction out.",
					res.StartTime.ValueString()))
		}
		window, ok := oncallWindowFromModel(ctx, res, diags)
		if !ok {
			complete = false
			continue
		}
		spec.restrictions = append(spec.restrictions, window)
	}
	if spec.restrictions == nil {
		spec.restrictions = []OncallTimeWindowAPI{}
	}
	if !complete {
		return nil
	}
	return spec
}

// validateOncallRuleTies refuses two rules of one rotation that the server's
// precedence cannot order (TeamError::AmbiguousRotations).
func validateOncallRuleTies(rotation string, p path.Path, specs []*oncallRuleSpec, diags *diag.Diagnostics) {
	for i := range specs {
		if specs[i] == nil {
			continue
		}
		for j := i + 1; j < len(specs); j++ {
			if specs[j] == nil || !oncallRulesTie(specs[i], specs[j]) {
				continue
			}
			diags.AddAttributeError(p.AtName("shift_rule").AtListIndex(j).AtName("priority"), "Ambiguous shift rules",
				fmt.Sprintf("In rotation %q, the shift rules %q and %q can apply at the same time and neither "+
					"outranks the other; give one a higher priority.", rotation, specs[i].name, specs[j].name))
			break
		}
	}
}

// oncallRulesTie mirrors rules_tie in src/config/src/meta/oncall/team.rs.
func oncallRulesTie(a, b *oncallRuleSpec) bool {
	if a.priority != b.priority {
		return false
	}
	if reflect.DeepEqual(a.restrictions, b.restrictions) {
		return true
	}
	return len(a.restrictions) == len(b.restrictions) &&
		a.anchor == b.anchor &&
		oncallValidityOverlaps(a, b) &&
		oncallMasksIntersect(a.restrictions, b.restrictions)
}

func oncallValidityOverlaps(a, b *oncallRuleSpec) bool {
	start, end := int64(-1<<63), int64(1<<63-1)
	for _, s := range []*int64{a.startsAt, b.startsAt} {
		if s != nil && *s > start {
			start = *s
		}
	}
	for _, e := range []*int64{a.endsAt, b.endsAt} {
		if e != nil && *e < end {
			end = *e
		}
	}
	return start < end
}

// oncallMasksIntersect reports whether some minute of the local week is
// covered by both sets of restrictions (an empty set covers every minute).
func oncallMasksIntersect(a, b []OncallTimeWindowAPI) bool {
	for bit := int64(0); bit < 7*oncallMinutesPerDay; bit++ {
		day, minute := bit/oncallMinutesPerDay, bit%oncallMinutesPerDay
		if oncallRestrictionsCover(a, day, minute) && oncallRestrictionsCover(b, day, minute) {
			return true
		}
	}
	return false
}

func oncallRestrictionsCover(windows []OncallTimeWindowAPI, day, minute int64) bool {
	if len(windows) == 0 {
		return true
	}
	for _, w := range windows {
		if oncallWindowCovers(w, day, minute) {
			return true
		}
	}
	return false
}

// oncallWindowCovers mirrors TimeWindow::covers_local in rotation.rs.
func oncallWindowCovers(w OncallTimeWindowAPI, day, minute int64) bool {
	var inTime bool
	if w.StartMinute <= w.EndMinute {
		inTime = minute >= w.StartMinute && minute < w.EndMinute
	} else {
		inTime = minute >= w.StartMinute || minute < w.EndMinute
	}
	if !inTime {
		return false
	}
	effective := day
	if w.StartMinute > w.EndMinute && minute < w.EndMinute {
		effective = (day + 6) % 7
	}
	if len(w.Days) == 0 {
		return true
	}
	for _, d := range w.Days {
		if d == effective {
			return true
		}
	}
	return false
}

// oncallKnownObjects decodes the elements of a list of blocks. An element
// that is unknown is returned as nil; an unknown or null list yields nil.
func oncallKnownObjects[T any](ctx context.Context, list types.List, diags *diag.Diagnostics) []*T {
	if !knownAndSet(list) {
		return nil
	}
	out := make([]*T, 0, len(list.Elements()))
	for _, el := range list.Elements() {
		obj, ok := el.(types.Object)
		if !ok || obj.IsUnknown() || obj.IsNull() {
			out = append(out, nil)
			continue
		}
		var m T
		diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{UnhandledUnknownAsEmpty: true})...)
		out = append(out, &m)
	}
	return out
}

// ModifyPlan makes an unset timezone mean the team's timezone. When the
// schedule changes anyway, the framework already plans the unset timezone as
// unknown and the PUT leaves it out, so the server applies the team's. When
// nothing else changes, the planned timezone would stay what the state holds,
// which differs from the team's after `timezone` is removed from the
// configuration, or after an import of a schedule kept in another zone; the
// timezone is planned as unknown, and the PUT leaves it out.
func (r *OncallScheduleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || r.client == nil {
		return
	}
	var config types.String
	var plan, state OncallScheduleResourceModel
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("timezone"), &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !config.IsNull() || !knownAndSet(plan.Timezone) ||
		!knownAndSet(plan.TeamID) || plan.TeamID.ValueString() != state.TeamID.ValueString() {
		return
	}
	org := resolveOrg(r.client, plan.OrgID)
	if org == "" {
		return
	}
	teamTZ, err := r.client.oncallScheduleTeamTimezone(ctx, org, plan.TeamID.ValueString())
	if err != nil {
		// Planning goes on without it; the apply reports a real problem.
		resp.Diagnostics.AddWarning("Could not read the on-call team's timezone",
			"The plan keeps the schedule's current timezone. "+err.Error())
		return
	}
	// Unknown rather than the team's value: the PUT then leaves the timezone
	// out, so the server applies the team's timezone as it is at apply time.
	if teamTZ != "" && teamTZ != plan.Timezone.ValueString() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("timezone"), types.StringUnknown())...)
	}
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *OncallScheduleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallScheduleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, "creating", &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallScheduleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OncallScheduleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, "updating", &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// write PUTs the planned schedule and fills the model from what was stored.
func (r *OncallScheduleResource) write(ctx context.Context, action string, plan *OncallScheduleResourceModel, diags *diag.Diagnostics) {
	org := requireOrg(r.client, plan.OrgID, diags)
	if diags.HasError() {
		return
	}
	team := plan.TeamID.ValueString()
	body := oncallScheduleWriteFromModel(ctx, plan, diags)
	if diags.HasError() {
		return
	}
	stored, err := r.client.PutOncallSchedule(ctx, org, team, body)
	if err != nil {
		summary, detail := oncallScheduleErrorDiag(action, err)
		diags.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ID = types.StringValue(team)
	applyOncallScheduleToModel(ctx, stored, plan, diags)
}

func (r *OncallScheduleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallScheduleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	team := state.TeamID.ValueString()
	if team == "" {
		team = state.ID.ValueString()
	}
	s, err := r.client.GetOncallSchedule(ctx, org, team)
	if err != nil {
		summary, detail := oncallScheduleErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if s == nil {
		// No schedule: the team was deleted, which deletes its schedule too.
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.TeamID = types.StringValue(team)
	state.ID = types.StringValue(team)
	applyOncallScheduleToModel(ctx, s, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Delete saves an empty schedule. The team keeps its schedule row, with no
// rotations, until it is deleted itself.
func (r *OncallScheduleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallScheduleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	team := state.TeamID.ValueString()
	_, err := r.client.PutOncallSchedule(ctx, org, team, oncallScheduleWriteAPI{Rotations: []OncallRotationAPI{}})
	if err == nil || errors.Is(err, errOncallTeamNotFound) {
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		resp.Diagnostics.AddError("OpenObserve refused to empty the on-call schedule",
			"Destroying this resource saves the team's schedule with no rotations, and the server refused: "+
				oncallScheduleMessage(apiErr.Body)+"\n\nChange the team's escalation policy (for example the "+
				"`openobserve_oncall_escalation_policy` resource) so it pages no rotation of this schedule, and "+
				"delete any current or upcoming override covering one, then apply again. To stop managing the schedule "+
				"without changing it, run `terraform state rm` on this resource instead.\n\n"+err.Error())
		return
	}
	summary, detail := oncallScheduleErrorDiag("deleting", err)
	if errors.Is(err, errOncallScheduleUnavailable) {
		detail += "\n\nTo stop managing the schedule anyway, run `terraform state rm` on this resource."
	}
	resp.Diagnostics.AddError(summary, detail)
}

func (r *OncallScheduleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, team, found := strings.Cut(req.ID, "/")
	if !found {
		org, team = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || team == "" || strings.Contains(team, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{team_id}`, or a bare `{team_id}` for the provider's organization.")
		return
	}
	s, err := r.client.GetOncallSchedule(ctx, org, team)
	if err != nil {
		summary, detail := oncallScheduleErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if s == nil {
		resp.Diagnostics.AddError("On-call schedule not found",
			fmt.Sprintf("Team %q in org %q has no schedule, or does not exist. A team gets a schedule when its "+
				"first members are added; to give it one with Terraform, create this resource instead of importing "+
				"it.", team, org))
		return
	}
	state := OncallScheduleResourceModel{
		ID:        types.StringValue(team),
		OrgID:     types.StringValue(org),
		TeamID:    types.StringValue(team),
		Rotations: types.ListNull(types.ObjectType{AttrTypes: oncallRotationAttrTy}),
	}
	applyOncallScheduleToModel(ctx, s, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

// oncallScheduleWriteFromModel builds the PUT body. An unset timezone is
// left out, so the server applies the team's.
func oncallScheduleWriteFromModel(ctx context.Context, m *OncallScheduleResourceModel, diags *diag.Diagnostics) oncallScheduleWriteAPI {
	body := oncallScheduleWriteAPI{Timezone: optString(m.Timezone), Rotations: []OncallRotationAPI{}}
	if body.Timezone != nil && *body.Timezone == "" {
		body.Timezone = nil
	}
	for _, rot := range oncallKnownObjects[oncallRotationModel](ctx, m.Rotations, diags) {
		if rot == nil {
			diags.AddError("Unknown rotation", "A rotation block is still unknown at apply time. This is a bug in the provider.")
			return body
		}
		apiRot := OncallRotationAPI{ID: rot.ID.ValueString(), Name: rot.Name.ValueString(), ShiftRules: []OncallShiftRuleAPI{}}
		for _, rule := range oncallKnownObjects[oncallShiftRuleModel](ctx, rot.ShiftRules, diags) {
			if rule == nil {
				diags.AddError("Unknown shift rule", "A shift_rule block is still unknown at apply time. This is a bug in the provider.")
				return body
			}
			apiRot.ShiftRules = append(apiRot.ShiftRules, oncallShiftRuleFromModel(ctx, rule, diags))
		}
		body.Rotations = append(body.Rotations, apiRot)
	}
	return body
}

func oncallShiftRuleFromModel(ctx context.Context, rule *oncallShiftRuleModel, diags *diag.Diagnostics) OncallShiftRuleAPI {
	out := OncallShiftRuleAPI{
		Name:         rule.Name.ValueString(),
		Members:      stringsFromList(ctx, rule.Members, diags),
		Priority:     rule.Priority.ValueInt64(),
		Restrictions: []OncallTimeWindowAPI{},
	}
	if out.Name == "" {
		out.Name = oncallDefaultShiftRuleName
	}
	if out.Members == nil {
		out.Members = []string{}
	}
	if d, err := parseOncallDuration(rule.ShiftLength.ValueString()); err == nil {
		out.ShiftMicros = d
	} else {
		diags.AddError("Invalid shift_length", err.Error())
	}
	if t, ok := parseRFC3339(rule.Anchor); ok {
		out.AnchorMicros = t.UnixMicro()
	} else {
		diags.AddError("Invalid anchor", fmt.Sprintf("%q is not an RFC 3339 timestamp.", rule.Anchor.ValueString()))
	}
	if t, ok := parseRFC3339(rule.StartsAt); ok {
		v := t.UnixMicro()
		out.StartsAt = &v
	}
	if t, ok := parseRFC3339(rule.EndsAt); ok {
		v := t.UnixMicro()
		out.EndsAt = &v
	}
	for _, res := range oncallKnownObjects[oncallRestrictionModel](ctx, rule.Restrictions, diags) {
		if res == nil {
			continue
		}
		if w, ok := oncallWindowFromModel(ctx, res, diags); ok {
			out.Restrictions = append(out.Restrictions, w)
		}
	}
	return out
}

// oncallWindowFromModel converts a restriction; ok is false while any part
// of it is unknown or invalid.
func oncallWindowFromModel(ctx context.Context, res *oncallRestrictionModel, diags *diag.Diagnostics) (OncallTimeWindowAPI, bool) {
	w := OncallTimeWindowAPI{Days: []int64{}}
	if res.Days.IsUnknown() {
		return w, false
	}
	if !res.Days.IsNull() {
		for _, el := range res.Days.Elements() {
			name, ok := el.(types.String)
			if !ok || !knownAndSet(name) {
				return w, false
			}
			idx := oncallDayIndex(name.ValueString())
			if idx < 0 {
				return w, false
			}
			w.Days = append(w.Days, idx)
		}
	}
	sort.Slice(w.Days, func(i, j int) bool { return w.Days[i] < w.Days[j] })
	start, ok1 := parseOncallClock(res.StartTime)
	end, ok2 := parseOncallClock(res.EndTime)
	if !ok1 || !ok2 {
		return w, false
	}
	w.StartMinute, w.EndMinute = start, end
	return w, true
}

func oncallDayIndex(name string) int64 {
	for i, d := range oncallWeekdays {
		if d == name {
			return int64(i)
		}
	}
	return -1
}

// parseOncallClock reads HH:MM as minutes past midnight.
func parseOncallClock(v types.String) (int64, bool) {
	if !knownAndSet(v) || !oncallEndTimeRE.MatchString(v.ValueString()) {
		return 0, false
	}
	var h, m int64
	if _, err := fmt.Sscanf(v.ValueString(), "%d:%d", &h, &m); err != nil {
		return 0, false
	}
	return h*60 + m, true
}

func formatOncallClock(minutes int64) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// applyOncallScheduleToModel copies the stored schedule into the model,
// keeping the configured spelling of durations and instants that mean the
// same value, so a configuration written as `1h30m` or with a +05:30 offset
// does not show a diff.
func applyOncallScheduleToModel(ctx context.Context, s *OncallScheduleAPI, m *OncallScheduleResourceModel, diags *diag.Diagnostics) {
	m.Timezone = types.StringValue(s.Timezone)

	priorByID := map[string]*oncallRotationModel{}
	for _, rot := range oncallKnownObjects[oncallRotationModel](ctx, m.Rotations, diags) {
		if rot != nil && knownAndSet(rot.ID) {
			priorByID[rot.ID.ValueString()] = rot
		}
	}
	rotType := types.ObjectType{AttrTypes: oncallRotationAttrTy}
	ruleType := types.ObjectType{AttrTypes: oncallShiftRuleAttrTy}
	resType := types.ObjectType{AttrTypes: oncallRestrictionAttrTy}

	rotations := make([]attr.Value, 0, len(s.Rotations))
	for _, rot := range s.Rotations {
		var priorRules []*oncallShiftRuleModel
		if prior := priorByID[rot.ID]; prior != nil {
			priorRules = oncallKnownObjects[oncallShiftRuleModel](ctx, prior.ShiftRules, diags)
		}
		rules := make([]attr.Value, 0, len(rot.ShiftRules))
		for j, rule := range rot.ShiftRules {
			prior := &oncallShiftRuleModel{}
			if j < len(priorRules) && priorRules[j] != nil {
				prior = priorRules[j]
			}
			restrictions := make([]attr.Value, 0, len(rule.Restrictions))
			for _, w := range rule.Restrictions {
				days := types.SetNull(types.StringType)
				if len(w.Days) > 0 {
					names := make([]attr.Value, 0, len(w.Days))
					seen := map[int64]bool{}
					for _, d := range w.Days {
						// The server does not refuse a repeated day; a set holds it once.
						if d >= 0 && int(d) < len(oncallWeekdays) && !seen[d] {
							seen[d] = true
							names = append(names, types.StringValue(oncallWeekdays[d]))
						}
					}
					days = types.SetValueMust(types.StringType, names)
				}
				restrictions = append(restrictions, objectValue(oncallRestrictionAttrTy, map[string]attr.Value{
					"days":       days,
					"start_time": types.StringValue(formatOncallClock(w.StartMinute)),
					"end_time":   types.StringValue(formatOncallClock(w.EndMinute)),
				}, diags))
			}
			members := rule.Members
			if members == nil {
				members = []string{}
			}
			rules = append(rules, objectValue(oncallShiftRuleAttrTy, map[string]attr.Value{
				"name":         types.StringValue(rule.Name),
				"members":      listFromStrings(ctx, members, diags),
				"shift_length": oncallDurationToModel(prior.ShiftLength, rule.ShiftMicros),
				"anchor":       timestampToModel(prior.Anchor, rule.AnchorMicros),
				"priority":     types.Int64Value(rule.Priority),
				"starts_at":    oncallOptionalTimestamp(prior.StartsAt, rule.StartsAt),
				"ends_at":      oncallOptionalTimestamp(prior.EndsAt, rule.EndsAt),
				"restriction":  oncallListValue(resType, restrictions, diags),
			}, diags))
		}
		rotations = append(rotations, objectValue(oncallRotationAttrTy, map[string]attr.Value{
			"id":         types.StringValue(rot.ID),
			"name":       types.StringValue(rot.Name),
			"shift_rule": oncallListValue(ruleType, rules, diags),
		}, diags))
	}
	m.Rotations = oncallListValue(rotType, rotations, diags)
}

func oncallListValue(elemType attr.Type, elems []attr.Value, diags *diag.Diagnostics) types.List {
	v, d := types.ListValue(elemType, elems)
	diags.Append(d...)
	return v
}

func oncallOptionalTimestamp(prior types.String, micros *int64) types.String {
	if micros == nil {
		return types.StringNull()
	}
	return timestampToModel(prior, *micros)
}

// ---------------------------------------------------------------------------
// Durations
// ---------------------------------------------------------------------------

// parseOncallDuration reads a Go duration as a positive whole number of
// microseconds.
func parseOncallDuration(s string) (int64, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as 168h, 24h or 12h30m: %v", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q is not positive: a shift must last some time", s)
	}
	if d%time.Microsecond != 0 {
		return 0, fmt.Errorf("%q is not a whole number of microseconds, the server's unit", s)
	}
	return d.Microseconds(), nil
}

// formatOncallDuration writes microseconds in the largest unit that divides
// them: 604800000000 is 168h, 5400000000 is 90m.
func formatOncallDuration(micros int64) string {
	units := []struct {
		size   int64
		suffix string
	}{
		{3_600_000_000, "h"}, {60_000_000, "m"}, {1_000_000, "s"}, {1_000, "ms"}, {1, "us"},
	}
	for _, u := range units {
		if micros%u.size == 0 {
			return fmt.Sprintf("%d%s", micros/u.size, u.suffix)
		}
	}
	return fmt.Sprintf("%dus", micros)
}

// oncallDurationToModel keeps the prior spelling when it is the same length.
func oncallDurationToModel(prior types.String, micros int64) types.String {
	if knownAndSet(prior) {
		if d, err := parseOncallDuration(prior.ValueString()); err == nil && d == micros {
			return prior
		}
	}
	return types.StringValue(formatOncallDuration(micros))
}

type oncallDurationValidator struct{}

func (oncallDurationValidator) Description(context.Context) string {
	return "must be a positive Go duration such as 168h, 24h or 12h30m"
}

func (v oncallDurationValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (oncallDurationValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !knownAndSet(req.ConfigValue) {
		return
	}
	if _, err := parseOncallDuration(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid shift length", err.Error()+
			". Use a Go duration: h, m, s, ms and us are units, days are not, so a week is 168h.")
	}
}

// oncallNotBlankValidator refuses a value that is only whitespace, which the
// server trims to nothing and refuses.
type oncallNotBlankValidator struct{}

func (oncallNotBlankValidator) Description(context.Context) string { return "must not be blank" }

func (v oncallNotBlankValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (oncallNotBlankValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if knownAndSet(req.ConfigValue) && strings.TrimSpace(req.ConfigValue.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Blank value",
			"The server trims this value and refuses it when nothing is left; give it some visible text.")
	}
}
