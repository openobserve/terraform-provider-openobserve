package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeOncall stands in for the on-call routes the schedule uses, with the
// rules the provider depends on: GET answers null for a team without a
// schedule (or no team at all), PUT answers 404 for a missing team, refuses
// null arrays with 422, applies the team's timezone when none is sent, and
// stores everything else as sent.
type fakeOncall struct {
	t         *testing.T
	mu        sync.Mutex
	teams     map[string]string // team id -> timezone
	schedules map[string]map[string]any
	puts      []map[string]any
	// refuse makes every PUT answer 400 with this message.
	refuse string
	// disabled answers every route with 404, as with O2_ONCALL_ENABLED=false.
	disabled bool
}

func newFakeOncall(t *testing.T) (*fakeOncall, *Client) {
	t.Helper()
	f := &fakeOncall{t: t, teams: map[string]string{"t1": "Asia/Kolkata"}, schedules: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeOncall) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.disabled {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/default/oncall/")
	if rest == "schedule-presets" {
		_, _ = io.WriteString(w, `[{"id":"follow_the_sun","name":"Follow the sun","description":"d",`+
			`"layers":["a","b"],"inputs":[{"field":"groups","kind":"group_list","required":true}]}]`)
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] != "teams" {
		http.NotFound(w, r)
		return
	}
	team := parts[1]
	tz, teamExists := f.teams[team]
	if len(parts) == 2 && r.Method == http.MethodGet {
		if !teamExists {
			http.Error(w, `{"code":404,"message":"on-call team `+"`"+team+"`"+` not found"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": team, "timezone": tz})
		return
	}
	switch r.Method {
	case http.MethodGet:
		s, ok := f.schedules[team]
		if !ok {
			_, _ = io.WriteString(w, "null")
			return
		}
		out := map[string]any{"overrides": []any{map[string]any{"id": "o1"}}, "unavailability": []any{}}
		for k, v := range s {
			out[k] = v
		}
		_ = json.NewEncoder(w).Encode(out)
	case http.MethodPut:
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "null") {
			http.Error(w, `{"code":422,"message":"invalid type: null, expected a sequence"}`, http.StatusUnprocessableEntity)
			return
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("PUT body is not JSON: %v", err)
		}
		f.puts = append(f.puts, body)
		if !teamExists {
			http.Error(w, `{"code":404,"message":"on-call team `+"`"+team+"`"+` not found"}`, http.StatusNotFound)
			return
		}
		if f.refuse != "" {
			http.Error(w, `{"code":400,"message":"`+f.refuse+`"}`, http.StatusBadRequest)
			return
		}
		if body["timezone"] != nil {
			tz = body["timezone"].(string)
		}
		s := map[string]any{"id": "s1", "org_id": "default", "team_id": team, "timezone": tz,
			"rotations": body["rotations"], "created_at": 1, "updated_at": 2}
		f.schedules[team] = s
		_ = json.NewEncoder(w).Encode(s)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

// ---------------------------------------------------------------------------
// Model helpers
// ---------------------------------------------------------------------------

func oncallRestriction(days []string, start, end string) attr.Value {
	d := types.SetNull(types.StringType)
	if days != nil {
		d = stringSetOf(days...)
	}
	return types.ObjectValueMust(oncallRestrictionAttrTy, map[string]attr.Value{
		"days": d, "start_time": types.StringValue(start), "end_time": types.StringValue(end),
	})
}

type testRule struct {
	name, length, anchor string
	members              []string
	priority             int64
	startsAt, endsAt     string
	restrictions         []attr.Value
}

func oncallRule(r testRule) attr.Value {
	members := make([]attr.Value, 0, len(r.members))
	for _, m := range r.members {
		members = append(members, types.StringValue(m))
	}
	opt := func(s string) types.String {
		if s == "" {
			return types.StringNull()
		}
		return types.StringValue(s)
	}
	name := r.name
	if name == "" {
		name = "Base"
	}
	if r.restrictions == nil {
		r.restrictions = []attr.Value{}
	}
	return types.ObjectValueMust(oncallShiftRuleAttrTy, map[string]attr.Value{
		"name":         types.StringValue(name),
		"members":      types.ListValueMust(types.StringType, members),
		"shift_length": types.StringValue(r.length),
		"anchor":       types.StringValue(r.anchor),
		"priority":     types.Int64Value(r.priority),
		"starts_at":    opt(r.startsAt),
		"ends_at":      opt(r.endsAt),
		"restriction":  types.ListValueMust(types.ObjectType{AttrTypes: oncallRestrictionAttrTy}, r.restrictions),
	})
}

func oncallRotation(id, name string, rules ...attr.Value) attr.Value {
	return types.ObjectValueMust(oncallRotationAttrTy, map[string]attr.Value{
		"id":         types.StringValue(id),
		"name":       types.StringValue(name),
		"shift_rule": types.ListValueMust(types.ObjectType{AttrTypes: oncallShiftRuleAttrTy}, rules),
	})
}

func oncallRotations(rots ...attr.Value) types.List {
	return types.ListValueMust(types.ObjectType{AttrTypes: oncallRotationAttrTy}, rots)
}

// oncallPlan is a schedule with a follow-the-sun primary and a night-only
// secondary, written with an offset anchor and a mixed-unit duration.
func oncallPlan() OncallScheduleResourceModel {
	return OncallScheduleResourceModel{
		ID:       types.StringUnknown(),
		OrgID:    types.StringUnknown(),
		TeamID:   types.StringValue("t1"),
		Timezone: types.StringUnknown(),
		Rotations: oncallRotations(
			oncallRotation("primary", "Primary",
				oncallRule(testRule{name: "Business hours", members: []string{"a@x.io", "b@x.io"}, length: "24h",
					anchor: "2026-01-05T09:00:00+05:30", priority: 1,
					restrictions: []attr.Value{oncallRestriction([]string{"fri", "mon"}, "09:00", "18:00")}}),
				oncallRule(testRule{members: []string{"b@x.io", "a@x.io"}, length: "168h", anchor: "2026-01-05T00:00:00Z"}),
			),
			oncallRotation("secondary", "Secondary",
				oncallRule(testRule{members: []string{"b@x.io"}, length: "1h30m", anchor: "2026-01-05T00:00:00Z",
					endsAt:       "2030-01-01T00:00:00+01:00",
					restrictions: []attr.Value{oncallRestriction(nil, "22:00", "24:00")}}),
			),
		),
	}
}

func oncallState(t *testing.T, s tfsdk.State) OncallScheduleResourceModel {
	t.Helper()
	var m OncallScheduleResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func emptyOncallState(t *testing.T, r *OncallScheduleResource) tfsdk.State {
	t.Helper()
	p := tfValue(t, r, oncallPlan())
	return tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}
}

func createOncallSchedule(t *testing.T, r *OncallScheduleResource, plan OncallScheduleResourceModel) (OncallScheduleResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: emptyOncallState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return OncallScheduleResourceModel{}, resp.Diagnostics
	}
	return oncallState(t, resp.State), resp.Diagnostics
}

// ruleAt returns rule j of rotation i of a model.
func ruleAt(t *testing.T, m OncallScheduleResourceModel, i, j int) oncallShiftRuleModel {
	t.Helper()
	var diags diag.Diagnostics
	rots := oncallKnownObjects[oncallRotationModel](context.Background(), m.Rotations, &diags)
	rules := oncallKnownObjects[oncallShiftRuleModel](context.Background(), rots[i].ShiftRules, &diags)
	if diags.HasError() {
		t.Fatalf("decode: %v", diags)
	}
	return *rules[j]
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// A create sends microseconds, day numbers and minutes, leaves an unset
// timezone out so the team's applies, and reads back with the configured
// spellings.
func TestOncallScheduleCreate(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	got, diags := createOncallSchedule(t, r, oncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "t1" || got.OrgID.ValueString() != "default" || got.Timezone.ValueString() != "Asia/Kolkata" {
		t.Errorf("id/org/timezone: %v %v %v", got.ID, got.OrgID, got.Timezone)
	}
	if !got.Rotations.Equal(oncallPlan().Rotations) {
		t.Errorf("rotations did not read back as planned:\n got %v\nwant %v", got.Rotations, oncallPlan().Rotations)
	}

	body := fake.puts[0]
	if _, sent := body["timezone"]; sent {
		t.Errorf("timezone sent although unset: %v", body["timezone"])
	}
	rots := body["rotations"].([]any)
	business := rots[0].(map[string]any)["shift_rules"].([]any)[0].(map[string]any)
	if business["shift_micros"] != float64(86_400_000_000) || business["anchor_micros"] != float64(1767583800000000) ||
		business["priority"] != float64(1) {
		t.Errorf("business rule: %v", business)
	}
	window := business["restrictions"].([]any)[0].(map[string]any)
	if days := window["days"].([]any); len(days) != 2 || days[0] != float64(0) || days[1] != float64(4) {
		t.Errorf("days: got %v, want [0 4]", days)
	}
	if window["start_minute"] != float64(540) || window["end_minute"] != float64(1080) {
		t.Errorf("window: %v", window)
	}
	night := rots[1].(map[string]any)["shift_rules"].([]any)[0].(map[string]any)
	if night["shift_micros"] != float64(5_400_000_000) || night["ends_at"] != float64(1893452400000000) ||
		night["name"] != "Base" {
		t.Errorf("night rule: %v", night)
	}
	if _, sent := night["starts_at"]; sent {
		t.Errorf("starts_at sent although unset")
	}
	if nw := night["restrictions"].([]any)[0].(map[string]any); nw["end_minute"] != float64(1440) || len(nw["days"].([]any)) != 0 {
		t.Errorf("night window: %v", nw)
	}
}

// An explicit timezone is sent; an update sends the whole schedule again.
func TestOncallScheduleUpdateSendsTimezone(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	state, diags := createOncallSchedule(t, r, oncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	plan := state
	plan.Timezone = types.StringValue("Europe/Berlin")
	plan.Rotations = oncallRotations(oncallRotation("primary", "Primary",
		oncallRule(testRule{members: []string{"a@x.io"}, length: "12h", anchor: "2026-01-05T00:00:00Z"})))
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	got := oncallState(t, resp.State)
	if got.Timezone.ValueString() != "Europe/Berlin" || len(got.Rotations.Elements()) != 1 {
		t.Errorf("after update: %v %v", got.Timezone, got.Rotations)
	}
	if body := fake.puts[1]; body["timezone"] != "Europe/Berlin" || len(body["rotations"].([]any)) != 1 {
		t.Errorf("update body: %v", body)
	}
}

// A read keeps the configured spelling of an equal value, and shows a value
// changed on the server in canonical form.
func TestOncallScheduleReadReconciles(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	state, diags := createOncallSchedule(t, r, oncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	rule := fake.schedules["t1"]["rotations"].([]any)[1].(map[string]any)["shift_rules"].([]any)[0].(map[string]any)
	rule["shift_micros"] = float64(7_200_000_000)
	rule["anchor_micros"] = float64(1767571200500000)

	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	got := oncallState(t, resp.State)
	if a := ruleAt(t, got, 0, 0).Anchor.ValueString(); a != "2026-01-05T09:00:00+05:30" {
		t.Errorf("unchanged anchor: got %q, want the configured spelling", a)
	}
	night := ruleAt(t, got, 1, 0)
	if night.ShiftLength.ValueString() != "2h" || night.Anchor.ValueString() != "2026-01-05T00:00:00.5Z" {
		t.Errorf("changed values: got %v %v", night.ShiftLength, night.Anchor)
	}
	if night.EndsAt.ValueString() != "2030-01-01T00:00:00+01:00" {
		t.Errorf("ends_at: got %v", night.EndsAt)
	}
}

// A team without a schedule (or deleted, which deletes its schedule) is
// removed from state.
func TestOncallScheduleReadRemovesMissing(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	state, diags := createOncallSchedule(t, r, oncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	delete(fake.schedules, "t1")
	delete(fake.teams, "t1")
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read: diags %v, state null %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

// Destroy saves an empty schedule; a deleted team is not an error; a
// refusal says what to change and how to let go without changing it.
func TestOncallScheduleDelete(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		refuse     string
		dropTeam   bool
		wantErr    string
		wantStored bool
	}{
		"empties":   {wantStored: true},
		"team gone": {dropTeam: true},
		"refused": {refuse: "this team's escalation policy pages Primary, and the schedule being saved has no " +
			"such rotation, so those rungs would page nobody; keep the rotation, or edit the policy first",
			wantErr: "terraform state rm"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, client := newFakeOncall(t)
			r := &OncallScheduleResource{client: client}
			state, diags := createOncallSchedule(t, r, oncallPlan())
			if diags.HasError() {
				t.Fatalf("create: %v", diags)
			}
			fake.refuse = tc.refuse
			if tc.dropTeam {
				delete(fake.teams, "t1")
			}
			st := tfValue(t, r, state)
			resp := &resource.DeleteResponse{State: st}
			r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
			if tc.wantErr != "" {
				if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), tc.wantErr) ||
					!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "escalation policy pages Primary") {
					t.Errorf("want a refusal naming %q, got %v", tc.wantErr, resp.Diagnostics)
				}
				return
			}
			if resp.Diagnostics.HasError() {
				t.Fatalf("delete: %v", resp.Diagnostics)
			}
			last := fake.puts[len(fake.puts)-1]
			if rots, ok := last["rotations"].([]any); !ok || len(rots) != 0 {
				t.Errorf("delete body: %v", last)
			}
			if tc.wantStored && len(fake.schedules["t1"]["rotations"].([]any)) != 0 {
				t.Errorf("schedule not emptied: %v", fake.schedules["t1"])
			}
		})
	}
}

// Import accepts both id forms and shows values in canonical form.
func TestOncallScheduleImport(t *testing.T) {
	t.Parallel()
	_, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	if _, diags := createOncallSchedule(t, r, oncallPlan()); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for _, id := range []string{"default/t1", "t1"} {
		resp := &resource.ImportStateResponse{State: emptyOncallState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		got := oncallState(t, resp.State)
		if got.ID.ValueString() != "t1" || got.TeamID.ValueString() != "t1" || got.OrgID.ValueString() != "default" {
			t.Errorf("import %s: ids %v %v %v", id, got.ID, got.TeamID, got.OrgID)
		}
		business, night := ruleAt(t, got, 0, 0), ruleAt(t, got, 1, 0)
		if business.Anchor.ValueString() != "2026-01-05T03:30:00Z" || business.ShiftLength.ValueString() != "24h" {
			t.Errorf("import %s business: %v %v", id, business.Anchor, business.ShiftLength)
		}
		if night.ShiftLength.ValueString() != "90m" || night.EndsAt.ValueString() != "2029-12-31T23:00:00Z" ||
			!night.StartsAt.IsNull() {
			t.Errorf("import %s night: %v %v %v", id, night.ShiftLength, night.EndsAt, night.StartsAt)
		}
		var diags diag.Diagnostics
		res := oncallKnownObjects[oncallRestrictionModel](context.Background(), business.Restrictions, &diags)
		if len(res) != 1 || !res[0].Days.Equal(stringSetOf("mon", "fri")) || res[0].EndTime.ValueString() != "18:00" {
			t.Errorf("import %s restriction: %+v", id, res)
		}
	}
	for _, id := range []string{"default/missing", "a/b/c", "/t1"} {
		resp := &resource.ImportStateResponse{State: emptyOncallState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("import %s: want an error", id)
		}
	}
}

// A server without on-call, and a missing team, get diagnostics that say so.
func TestOncallScheduleErrors(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	plan := oncallPlan()
	plan.TeamID = types.StringValue("nope")
	_, diags := createOncallSchedule(t, r, plan)
	if !diags.HasError() || diags.Errors()[0].Summary() != "On-call team not found" {
		t.Errorf("missing team: %v", diags)
	}
	fake.refuse = "only members of this team can be on its rotations, and these people are not: `c@x.io`; add them to the team first"
	_, diags = createOncallSchedule(t, r, oncallPlan())
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "openobserve_oncall_team_member") {
		t.Errorf("non-member: %v", diags)
	}
	fake.disabled = true
	_, diags = createOncallSchedule(t, r, oncallPlan())
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Enterprise v1.2.0") {
		t.Errorf("disabled: %v", diags)
	}
	for _, e := range []*apiError{
		{StatusCode: 404, Body: "Organization not found"},
		{StatusCode: 403, Body: `{"code":403,"message":"Not Supported"}`},
	} {
		summary, _ := oncallScheduleErrorDiag("reading", oncallScheduleClassify(e))
		if !strings.Contains(summary, "Enterprise") {
			t.Errorf("%d: %q", e.StatusCode, summary)
		}
	}
}

// An unset timezone follows the team: with nothing else to change, a state
// in another timezone is planned as unknown, so the PUT leaves it out; a set
// one, and one for a team that is gone, are left alone.
func TestOncallScheduleModifyPlanTimezone(t *testing.T) {
	t.Parallel()
	_, client := newFakeOncall(t)
	r := &OncallScheduleResource{client: client}
	state, diags := createOncallSchedule(t, r, oncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	state.Timezone = types.StringValue("Europe/Berlin")
	gone := state
	gone.TeamID = types.StringValue("gone")
	same := state
	same.Timezone = types.StringValue("Asia/Kolkata")
	for name, tc := range map[string]struct {
		state       OncallScheduleResourceModel
		config      types.String
		wantUnknown bool
	}{
		"unset":                     {state, types.StringNull(), true},
		"set":                       {state, types.StringValue("Europe/Berlin"), false},
		"team gone":                 {gone, types.StringNull(), false},
		"unset, already the team's": {same, types.StringNull(), false},
	} {
		state := tc.state
		config := state
		config.ID, config.OrgID, config.Timezone = types.StringNull(), types.StringNull(), tc.config
		s, p, c := tfValue(t, r, state), tfValue(t, r, state), tfValue(t, r, config)
		resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: s, Plan: tfsdk.Plan(p), Config: tfsdk.Config(c)}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%s: %v", name, resp.Diagnostics)
		}
		var tz types.String
		resp.Plan.GetAttribute(context.Background(), path.Root("timezone"), &tz)
		if tz.IsUnknown() != tc.wantUnknown || (!tc.wantUnknown && !tz.Equal(state.Timezone)) {
			t.Errorf("%s: planned timezone %v, want unknown %v", name, tz, tc.wantUnknown)
		}
	}
}

func TestOncallScheduleValidateConfig(t *testing.T) {
	t.Parallel()
	base := func() testRule {
		return testRule{members: []string{"a@x.io"}, length: "24h", anchor: "2026-01-05T00:00:00Z"}
	}
	with := func(edit func(r *testRule)) attr.Value {
		r := base()
		edit(&r)
		return oncallRule(r)
	}
	cases := map[string]struct {
		rotations types.List
		wantErr   string
	}{
		"valid": {oncallPlan().Rotations, ""},
		"duplicate id ignoring case": {oncallRotations(
			oncallRotation("Primary", "A", oncallRule(base())),
			oncallRotation("primary", "B", oncallRule(base())),
		), "Duplicate rotation id"},
		"duplicate member ignoring case": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) { r.members = []string{"a@x.io", "A@x.io"} }))), "Duplicate shift rule member"},
		"ends before starts": {oncallRotations(oncallRotation("p", "P", with(func(r *testRule) {
			r.startsAt, r.endsAt = "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"
		}))), "ends before it starts"},
		"empty restriction": {oncallRotations(oncallRotation("p", "P", with(func(r *testRule) {
			r.restrictions = []attr.Value{oncallRestriction(nil, "09:00", "09:00")}
		}))), "Empty restriction"},
		"two catch-alls tie": {oncallRotations(oncallRotation("p", "P",
			oncallRule(base()), with(func(r *testRule) { r.name = "Other"; r.length = "12h" }))), "Ambiguous shift rules"},
		"overlapping windows tie": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) { r.restrictions = []attr.Value{oncallRestriction(nil, "08:00", "20:00")} }),
			with(func(r *testRule) {
				r.name = "Late"
				r.restrictions = []attr.Value{oncallRestriction(nil, "19:00", "02:00")}
			}))), "Ambiguous shift rules"},
		"disjoint windows": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) { r.restrictions = []attr.Value{oncallRestriction(nil, "08:00", "20:00")} }),
			with(func(r *testRule) {
				r.name = "Night"
				r.restrictions = []attr.Value{oncallRestriction(nil, "20:00", "08:00")}
			}))), ""},
		"different anchors": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) { r.restrictions = []attr.Value{oncallRestriction(nil, "08:00", "20:00")} }),
			with(func(r *testRule) {
				r.name = "Late"
				r.anchor = "2026-01-06T00:00:00Z"
				r.restrictions = []attr.Value{oncallRestriction(nil, "19:00", "02:00")}
			}))), ""},
		"same restrictions tie even with disjoint validity": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) { r.endsAt = "2027-01-01T00:00:00Z" }),
			with(func(r *testRule) { r.name = "Next"; r.startsAt = "2027-01-01T00:00:00Z" }))), "Ambiguous"},
		"priority breaks the tie": {oncallRotations(oncallRotation("p", "P",
			oncallRule(base()), with(func(r *testRule) { r.name = "Over"; r.priority = 1 }))), ""},
		"unknown rotation is skipped": {types.ListValueMust(types.ObjectType{AttrTypes: oncallRotationAttrTy},
			[]attr.Value{types.ObjectUnknown(oncallRotationAttrTy)}), ""},
		"unknown anchor skips the tie check": {oncallRotations(oncallRotation("p", "P",
			oncallRule(base()), oncallRuleWith(base(), "anchor", types.StringUnknown()))), ""},
		"unknown anchor still checks members": {oncallRotations(oncallRotation("p", "P",
			oncallRuleWith(with(func(r *testRule) { r.members = []string{"a@x.io", "A@X.IO"} }),
				"anchor", types.StringUnknown()))), "Duplicate shift rule member"},
		"unknown days still check an empty window": {oncallRotations(oncallRotation("p", "P",
			with(func(r *testRule) {
				r.restrictions = []attr.Value{types.ObjectValueMust(oncallRestrictionAttrTy, map[string]attr.Value{
					"days": types.SetUnknown(types.StringType), "start_time": types.StringValue("09:00"),
					"end_time": types.StringValue("09:00"),
				})}
			}))), "Empty restriction"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := OncallScheduleResourceModel{TeamID: types.StringValue("t1"), Rotations: tc.rotations}
			var diags diag.Diagnostics
			validateOncallSchedule(context.Background(), &m, &diags)
			if tc.wantErr == "" {
				if diags.HasError() {
					t.Errorf("unexpected: %v", diags)
				}
				return
			}
			if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), tc.wantErr) {
				t.Errorf("want %q, got %v", tc.wantErr, diags)
			}
		})
	}
}

func TestOncallDurations(t *testing.T) {
	t.Parallel()
	for micros, want := range map[int64]string{
		604_800_000_000: "168h", 5_400_000_000: "90m", 90_000_000: "90s", 1_500_000: "1500ms", 7: "7us",
	} {
		if got := formatOncallDuration(micros); got != want {
			t.Errorf("format %d: got %q, want %q", micros, got, want)
		}
		if back, err := parseOncallDuration(want); err != nil || back != micros {
			t.Errorf("parse %q: %d %v", want, back, err)
		}
	}
	for _, bad := range []string{"0s", "-1h", "7d", "1ns", ""} {
		if _, err := parseOncallDuration(bad); err == nil {
			t.Errorf("parse %q: want an error", bad)
		}
	}
	if got := oncallDurationToModel(types.StringValue("1h30m"), 5_400_000_000); got.ValueString() != "1h30m" {
		t.Errorf("kept spelling: %v", got)
	}
	if got := oncallDurationToModel(types.StringValue("1h30m"), 3_600_000_000); got.ValueString() != "1h" {
		t.Errorf("changed value: %v", got)
	}
}

// A window that wraps midnight belongs to the day it starts on.
func TestOncallWindowCovers(t *testing.T) {
	t.Parallel()
	friNight := OncallTimeWindowAPI{Days: []int64{4}, StartMinute: 22 * 60, EndMinute: 6 * 60}
	cases := []struct {
		day, minute int64
		want        bool
	}{
		{4, 23 * 60, true}, {5, 60, true}, {4, 60, false}, {5, 23 * 60, false}, {5, 6 * 60, false},
	}
	for _, c := range cases {
		if got := oncallWindowCovers(friNight, c.day, c.minute); got != c.want {
			t.Errorf("day %d minute %d: got %v, want %v", c.day, c.minute, got, c.want)
		}
	}
}

func TestOncallSchedulePresetsDataSource(t *testing.T) {
	t.Parallel()
	_, client := newFakeOncall(t)
	d := &OncallSchedulePresetsDataSource{client: client}
	ctx := context.Background()
	schemaResp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, schemaResp)
	typ := schemaResp.Schema.Type().TerraformType(ctx)
	config := tfsdk.Config{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, map[string]tftypes.Value{
		"id":      tftypes.NewValue(tftypes.String, nil),
		"org_id":  tftypes.NewValue(tftypes.String, nil),
		"presets": tftypes.NewValue(typ.(tftypes.Object).AttributeTypes["presets"], nil),
	})}
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: config.Raw.Copy()}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	var got OncallSchedulePresetsDataSourceModel
	resp.State.Get(ctx, &got)
	presets := oncallKnownObjectsAttrs(got.Presets)
	if got.ID.ValueString() != "default" || len(presets) != 1 ||
		presets[0]["id"].(types.String).ValueString() != "follow_the_sun" ||
		presets[0]["inputs"].(types.String).ValueString() != `[{"field":"groups","kind":"group_list","required":true}]` ||
		len(presets[0]["layers"].(types.List).Elements()) != 2 {
		t.Errorf("presets: %v", got.Presets)
	}
}

func oncallKnownObjectsAttrs(l types.List) []map[string]attr.Value {
	out := []map[string]attr.Value{}
	for _, el := range l.Elements() {
		out = append(out, el.(types.Object).Attributes())
	}
	return out
}

// oncallRuleWith returns a shift rule with one attribute replaced.
func oncallRuleWith(rule any, name string, v attr.Value) attr.Value {
	var obj types.Object
	switch r := rule.(type) {
	case testRule:
		obj = oncallRule(r).(types.Object)
	case attr.Value:
		obj = r.(types.Object)
	}
	attrs := obj.Attributes()
	attrs[name] = v
	return types.ObjectValueMust(oncallShiftRuleAttrTy, attrs)
}
