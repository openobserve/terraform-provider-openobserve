package provider

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestDiffStrings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		current    []string
		desired    []string
		wantAdd    []string
		wantRemove []string
	}{
		{
			name:    "no change",
			current: []string{"a", "b"},
			desired: []string{"a", "b"},
		},
		{
			name:    "additions only",
			current: []string{"a"},
			desired: []string{"a", "b", "c"},
			wantAdd: []string{"b", "c"},
		},
		{
			name:       "removals only",
			current:    []string{"a", "b", "c"},
			desired:    []string{"a"},
			wantRemove: []string{"b", "c"},
		},
		{
			name:       "replacement",
			current:    []string{"a"},
			desired:    []string{"b"},
			wantAdd:    []string{"b"},
			wantRemove: []string{"a"},
		},
		{
			name:       "empty desired clears everything",
			current:    []string{"a", "b"},
			desired:    nil,
			wantRemove: []string{"a", "b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			add, remove := diffStrings(tt.current, tt.desired)
			assertStrings(t, "add", add, tt.wantAdd)
			assertStrings(t, "remove", remove, tt.wantRemove)
		})
	}
}

func TestDiffPermissions(t *testing.T) {
	t.Parallel()

	current := []EntityAuthorization{
		{Object: "stream", Permission: "AllowList"},
		{Object: "dashboard", Permission: "AllowAll"},
	}
	desired := []EntityAuthorization{
		{Object: "stream", Permission: "AllowList"},
		{Object: "stream", Permission: "AllowGet"},
	}

	add, remove := diffPermissions(current, desired)

	if len(add) != 1 || add[0].Object != "stream" || add[0].Permission != "AllowGet" {
		t.Errorf("add = %+v, want a single stream/AllowGet grant", add)
	}
	if len(remove) != 1 || remove[0].Object != "dashboard" {
		t.Errorf("remove = %+v, want the dashboard grant", remove)
	}
}

func TestDiffPermissionsDistinguishesPermissionLevel(t *testing.T) {
	t.Parallel()

	// The same object at a different grant level is a different permission, so
	// the old level has to be revoked rather than silently left in place.
	current := []EntityAuthorization{{Object: "stream:logs", Permission: "AllowAll"}}
	desired := []EntityAuthorization{{Object: "stream:logs", Permission: "AllowGet"}}

	add, remove := diffPermissions(current, desired)

	if len(add) != 1 || add[0].Permission != "AllowGet" {
		t.Errorf("add = %+v, want AllowGet", add)
	}
	if len(remove) != 1 || remove[0].Permission != "AllowAll" {
		t.Errorf("remove = %+v, want AllowAll", remove)
	}
}

func TestJSONSubset(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
		got  string
		ok   bool
	}{
		{
			name: "server adds a field",
			want: `{"title":"CPU"}`,
			got:  `{"title":"CPU","dashboardId":"abc","created":"2026-01-01"}`,
			ok:   true,
		},
		{
			name: "server changed a managed field",
			want: `{"title":"CPU"}`,
			got:  `{"title":"Memory","dashboardId":"abc"}`,
			ok:   false,
		},
		{
			name: "nested additions are allowed",
			want: `{"panels":[{"id":"p1"}]}`,
			got:  `{"panels":[{"id":"p1","layout":{"w":6}}]}`,
			ok:   true,
		},
		{
			name: "a dropped panel is drift",
			want: `{"panels":[{"id":"p1"},{"id":"p2"}]}`,
			got:  `{"panels":[{"id":"p1"}]}`,
			ok:   false,
		},
		{
			name: "a missing key is drift",
			want: `{"title":"CPU","description":"x"}`,
			got:  `{"title":"CPU"}`,
			ok:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var want, got any
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatalf("unmarshaling want: %v", err)
			}
			if err := json.Unmarshal([]byte(tt.got), &got); err != nil {
				t.Fatalf("unmarshaling got: %v", err)
			}
			if jsonSubset(want, got) != tt.ok {
				t.Errorf("jsonSubset() = %v, want %v", !tt.ok, tt.ok)
			}
		})
	}
}

func TestReconcileJSONKeepsConfiguredDocument(t *testing.T) {
	t.Parallel()

	var diags diag.Diagnostics
	configured := types.StringValue(`{"title":"CPU","version":5}`)
	server := json.RawMessage(`{"title":"CPU","version":5,"dashboardId":"abc"}`)

	got := reconcileJSON(configured, server, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	// Server-added fields must not surface as drift.
	if got.ValueString() != `{"title":"CPU","version":5}` {
		t.Errorf("reconcileJSON() = %q, want the configured document back", got.ValueString())
	}
}

func TestReconcileJSONKeepsConfiguredSpelling(t *testing.T) {
	t.Parallel()

	// Terraform compares the applied value with the planned one byte for
	// byte, so the configured text has to come back as written: indentation,
	// key order, number spelling and characters json.Marshal would escape.
	configured := "{\n  \"version\": 8,\n  \"title\": \"a & b\",\n  \"width\": 2.0\n}"
	server := json.RawMessage(`{"dashboardId":"abc","title":"a & b","version":8,"width":2}`)

	var diags diag.Diagnostics
	got := reconcileJSON(types.StringValue(configured), server, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if got.ValueString() != configured {
		t.Errorf("reconcileJSON() = %q, want the configured text %q", got.ValueString(), configured)
	}
}

func TestReconcileJSONReportsRealDrift(t *testing.T) {
	t.Parallel()

	var diags diag.Diagnostics
	configured := types.StringValue(`{"title":"CPU"}`)
	server := json.RawMessage(`{"title":"Memory","dashboardId":"abc"}`)

	got := reconcileJSON(configured, server, &diags)

	if got.ValueString() == `{"title":"CPU"}` {
		t.Error("a changed title must be reported as drift, not masked")
	}
	if !contains(got.ValueString(), "Memory") {
		t.Errorf("reconcileJSON() = %q, want the server document", got.ValueString())
	}
}

func TestNormalizeJSONIsStable(t *testing.T) {
	t.Parallel()

	a, err := normalizeJSON([]byte(`{"b":2,"a":1}`))
	if err != nil {
		t.Fatalf("normalizeJSON: %v", err)
	}
	b, err := normalizeJSON([]byte("{\n  \"a\": 1,\n  \"b\": 2\n}"))
	if err != nil {
		t.Fatalf("normalizeJSON: %v", err)
	}
	if a != b {
		t.Errorf("documents differing only in key order and whitespace normalized differently: %q vs %q", a, b)
	}
}

func TestEncodeConditionValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "integer becomes a JSON number", in: "100", want: "100"},
		{name: "float becomes a JSON number", in: "1.5", want: "1.5"},
		{name: "negative number stays numeric", in: "-3", want: "-3"},
		{name: "text becomes a JSON string", in: "error", want: `"error"`},
		{name: "text needing escapes is quoted", in: `a"b`, want: `"a\"b"`},
		{name: "empty becomes an empty string", in: "", want: `""`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			got := string(encodeConditionValue(tt.in, &diags))
			if got != tt.want {
				t.Errorf("encodeConditionValue(%q) = %s, want %s", tt.in, got, tt.want)
			}
		})
	}
}

func TestConditionValueRoundTrips(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"100", "1.5", "error", "a b c"} {
		var diags diag.Diagnostics
		encoded := encodeConditionValue(in, &diags)
		if got := decodeConditionValue(encoded).ValueString(); got != in {
			t.Errorf("round trip of %q produced %q", in, got)
		}
	}
}

func TestPartitionTypeConversion(t *testing.T) {
	t.Parallel()

	kind, buckets := partitionTypeFromAPI("value")
	if kind != "value" || !buckets.IsNull() {
		t.Errorf("value partition decoded as (%q, %v)", kind, buckets)
	}

	kind, buckets = partitionTypeFromAPI(map[string]any{"hash": float64(32)})
	if kind != "hash" || buckets.ValueInt64() != 32 {
		t.Errorf("hash partition decoded as (%q, %v)", kind, buckets)
	}

	encoded := partitionTypeToAPI("hash", types.Int64Value(32))
	m, ok := encoded.(map[string]any)
	if !ok || m["hash"] != int64(32) {
		t.Errorf("hash partition encoded as %#v, want {\"hash\": 32}", encoded)
	}

	if got := partitionTypeToAPI("value", types.Int64Null()); got != "value" {
		t.Errorf("value partition encoded as %#v, want the bare string", got)
	}
}

func TestSamePartitionType(t *testing.T) {
	t.Parallel()

	if !samePartitionType("value", "value") {
		t.Error("identical value partitions compared unequal")
	}
	if samePartitionType("value", "prefix") {
		t.Error("value and prefix partitions compared equal")
	}
	if samePartitionType("value", map[string]any{"hash": float64(16)}) {
		t.Error("value and hash partitions compared equal")
	}
	if !samePartitionType(map[string]any{"hash": float64(16)}, map[string]any{"hash": float64(16)}) {
		t.Error("identical hash partitions compared unequal")
	}
	if samePartitionType(map[string]any{"hash": float64(16)}, map[string]any{"hash": float64(32)}) {
		t.Error("hash partitions with different bucket counts compared equal")
	}
}

func TestDashboardBodySelectsVersionedSlot(t *testing.T) {
	t.Parallel()

	d := &DashboardAPI{
		V5:      json.RawMessage(`{"title":"five"}`),
		Version: 5,
	}
	if got := string(d.Body()); got != `{"title":"five"}` {
		t.Errorf("Body() = %s, want the v5 document", got)
	}
	if d.Title() != "five" {
		t.Errorf("Title() = %q, want %q", d.Title(), "five")
	}

	// An unrecognised version must still find the populated slot rather than
	// returning nothing, so a newer server does not break reads.
	unknown := &DashboardAPI{
		V8:      json.RawMessage(`{"title":"eight","dashboardId":"abc"}`),
		Version: 99,
	}
	if unknown.DashboardID() != "abc" {
		t.Errorf("DashboardID() = %q, want %q", unknown.DashboardID(), "abc")
	}
}

func TestIsAlreadyExists(t *testing.T) {
	t.Parallel()

	if !isAlreadyExists(&apiError{StatusCode: 400, Body: `{"message":"stream already exists"}`}) {
		t.Error("a 400 reporting an existing object should be recognised")
	}
	if !isAlreadyExists(&apiError{StatusCode: 409, Body: "conflict"}) {
		t.Error("a 409 should be recognised")
	}
	if isAlreadyExists(&apiError{StatusCode: 400, Body: "invalid email"}) {
		t.Error("an unrelated 400 must not be treated as a conflict")
	}
	if isAlreadyExists(&apiError{StatusCode: 500, Body: "already exists"}) {
		t.Error("a 500 must not be treated as a conflict")
	}
}

func TestIsNotFound(t *testing.T) {
	t.Parallel()

	if !isNotFound(&apiError{StatusCode: 404}) {
		t.Error("a 404 should be recognised")
	}
	if isNotFound(&apiError{StatusCode: 500}) {
		t.Error("a 500 must not be treated as not-found")
	}
}

func TestResolveOrgPrefersResourceValue(t *testing.T) {
	t.Parallel()

	c := newClient("http://localhost:5080", "u", "p", "default")

	if got := resolveOrg(c, types.StringValue("team-a")); got != "team-a" {
		t.Errorf("resolveOrg() = %q, want the resource value", got)
	}
	if got := resolveOrg(c, types.StringNull()); got != "default" {
		t.Errorf("resolveOrg() = %q, want the provider default", got)
	}
	if got := resolveOrg(c, types.StringUnknown()); got != "default" {
		t.Errorf("resolveOrg() with an unknown value = %q, want the provider default", got)
	}
}

func TestWithDashboardID(t *testing.T) {
	t.Parallel()

	out, err := withDashboardID(json.RawMessage(`{"title":"CPU"}`), "abc123")
	if err != nil {
		t.Fatalf("withDashboardID: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshaling result: %v", err)
	}
	if doc["dashboardId"] != "abc123" {
		t.Errorf("dashboardId = %v, want abc123", doc["dashboardId"])
	}
	if doc["title"] != "CPU" {
		t.Error("withDashboardID must leave the rest of the document alone")
	}

	if _, err := withDashboardID(json.RawMessage(`["not an object"]`), "abc"); err == nil {
		t.Error("a non-object document should be rejected")
	}
}

func assertStrings(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s = %v, want %v", label, got, want)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s = %v, want %v", label, got, want)
			return
		}
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

func TestIsBeingDeleted(t *testing.T) {
	t.Parallel()

	// Stream deletion is asynchronous, so a retried destroy sees this instead
	// of a 404 and must still succeed.
	if !isBeingDeleted(&apiError{StatusCode: 400, Body: `{"code":400,"message":"stream [logs] is being deleted"}`}) {
		t.Error("an in-flight deletion should be recognised")
	}
	if isBeingDeleted(&apiError{StatusCode: 400, Body: "some other problem"}) {
		t.Error("an unrelated 400 must not be treated as an in-flight deletion")
	}
}

func TestExpandPermissionObject(t *testing.T) {
	t.Parallel()

	// A bare resource type means "every entity of this type", which OpenObserve
	// stores against an organization-scoped wildcard.
	if got := expandPermissionObject("stream", "myorg"); got != "stream:_all_myorg" {
		t.Errorf("expandPermissionObject(\"stream\") = %q, want %q", got, "stream:_all_myorg")
	}
	// An object that already names an entity is passed through untouched.
	if got := expandPermissionObject("stream:payments", "myorg"); got != "stream:payments" {
		t.Errorf("expandPermissionObject(\"stream:payments\") = %q, want it unchanged", got)
	}
	// So is an explicitly written wildcard.
	if got := expandPermissionObject("stream:_all_myorg", "myorg"); got != "stream:_all_myorg" {
		t.Errorf("expandPermissionObject on an explicit wildcard = %q, want it unchanged", got)
	}
}

func TestReconcilePermissionsKeepsShorthand(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var diags diag.Diagnostics

	configured := permissionSet(t, &diags, [][2]string{
		{"stream", "AllowList"},
		{"dashboard", "AllowGet"},
	})
	// The server only ever reports the expanded form.
	server := []EntityAuthorization{
		{Object: "stream:_all_myorg", Permission: "AllowList"},
		{Object: "dashboard:_all_myorg", Permission: "AllowGet"},
	}

	got := reconcilePermissions(ctx, "myorg", configured, server, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if !got.Equal(configured) {
		t.Errorf("shorthand was rewritten to %v; it should survive a read unchanged", got)
	}
}

func TestReconcilePermissionsReportsRealDrift(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var diags diag.Diagnostics

	configured := permissionSet(t, &diags, [][2]string{{"stream", "AllowList"}})
	// Someone granted more than the configuration asks for.
	server := []EntityAuthorization{
		{Object: "stream:_all_myorg", Permission: "AllowList"},
		{Object: "stream:_all_myorg", Permission: "AllowDelete"},
	}

	got := reconcilePermissions(ctx, "myorg", configured, server, &diags)

	if got.Equal(configured) {
		t.Error("an extra grant on the server must be reported as drift, not masked")
	}
}

// permissionSet builds a permissions set value from {object, permission} pairs.
func permissionSet(t *testing.T, diags *diag.Diagnostics, pairs [][2]string) types.Set {
	t.Helper()

	values := make([]attr.Value, 0, len(pairs))
	for _, p := range pairs {
		values = append(values, objectValue(rolePermissionAttrTypes, map[string]attr.Value{
			"object":     types.StringValue(p[0]),
			"permission": types.StringValue(p[1]),
		}, diags))
	}
	set, d := types.SetValue(types.ObjectType{AttrTypes: rolePermissionAttrTypes}, values)
	diags.Append(d...)
	if diags.HasError() {
		t.Fatalf("building permission set: %+v", diags)
	}
	return set
}

// TestApplyAlertToModelKeepsConfiguredOperatorSpelling drives the real read
// path, not the reconciliation helper on its own.
//
// The distinction matters: the bug was a single line in applyAlertToModel that
// stored the server's document verbatim. A test that calls conditionsToModel
// directly still passes with that line reverted, so it guards the helper and
// not the fix.
//
// Hermetic on purpose. The integration test needs a live server and is skipped
// in CI, which would leave this with no coverage at all.
func TestApplyAlertToModelKeepsConfiguredOperatorSpelling(t *testing.T) {
	const configured = `{"or":[{"column":"message","operator":"Contains","value":"x","ignore_case":false}]}`
	// What the server answers with: same predicate, operator lowered.
	const returned = `{"or":[{"column":"message","operator":"contains","value":"x","ignore_case":false}]}`

	r := &AlertResource{}
	model := &AlertResourceModel{
		QueryCondition: &AlertQueryConditionModel{
			QueryType:  types.StringValue("custom"),
			Conditions: types.StringValue(configured),
		},
	}
	alert := &AlertAPI{
		Name: "spelling", StreamType: "logs", StreamName: "logs",
		QueryCondition: AlertQueryConditionAPI{
			QueryType:  "custom",
			Conditions: json.RawMessage(returned),
		},
	}

	var diags diag.Diagnostics
	r.applyAlertToModel(context.Background(), alert, model, &diags)
	if diags.HasError() {
		t.Fatalf("applyAlertToModel: %v", diags.Errors())
	}

	got := model.QueryCondition.Conditions.ValueString()
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", got, err)
	}
	op := doc["or"].([]any)[0].(map[string]any)["operator"]
	if op != "Contains" {
		t.Errorf("operator = %v, want %q (state took the server's spelling, which is an "+
			"inconsistent result after apply); full document: %s", op, "Contains", got)
	}
}

// TestNormalizeConditionOperatorsWalksEveryNestingForm covers the three shapes
// the server accepts, including `not`, which holds an object rather than an
// array.
func TestNormalizeConditionOperatorsWalksEveryNestingForm(t *testing.T) {
	// Compared as parsed structures, not as text: json.Marshal HTML-escapes
	// `>` to >, so a `>=` operator never appears literally in the output.
	for _, tc := range []struct{ name, in, want string }{
		{"or", `{"or":[{"operator":"Contains"}]}`, `{"or":[{"operator":"contains"}]}`},
		{"and", `{"and":[{"operator":"NotContains"}]}`, `{"and":[{"operator":"not_contains"}]}`},
		{"not object", `{"not":{"operator":"IsNull"}}`, `{"not":{"operator":"is_null"}}`},
		{"nested", `{"or":[{"and":[{"operator":"IsNotEmpty"}]}]}`, `{"or":[{"and":[{"operator":"is_not_empty"}]}]}`},
		{"snake stays put", `{"or":[{"operator":"contains"}]}`, `{"or":[{"operator":"contains"}]}`},
		{"symbol untouched", `{"or":[{"operator":">="}]}`, `{"or":[{"operator":">="}]}`},
		{"unknown untouched", `{"or":[{"operator":"Weird"}]}`, `{"or":[{"operator":"Weird"}]}`},
		{"non-string operator untouched", `{"or":[{"operator":5}]}`, `{"or":[{"operator":5}]}`},
		{"other keys untouched", `{"or":[{"column":"Contains"}]}`, `{"or":[{"column":"Contains"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc, want any
			if err := json.Unmarshal([]byte(tc.in), &doc); err != nil {
				t.Fatalf("unmarshal in: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatalf("unmarshal want: %v", err)
			}
			got := normalizeConditionOperators(doc)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("normalized %s\n got %#v\nwant %#v", tc.in, got, want)
			}
		})
	}
}

// TestApplyPipelineToModelKeepsConfiguredOperatorSpelling is the pipeline twin
// of TestApplyAlertToModelKeepsConfiguredOperatorSpelling.
//
// A condition node carries the same document an alert does, and the server
// rewrites it the same way, so it needs its own coverage: reverting the
// pipeline call site alone leaves every alert test green.
func TestApplyPipelineToModelKeepsConfiguredOperatorSpelling(t *testing.T) {
	const configured = `{"or":[{"column":"level","operator":"Contains","value":"error","ignore_case":false}]}`
	const returned = `{"or":[{"column":"level","operator":"contains","value":"error","ignore_case":false}]}`

	r := &PipelineResource{}
	model := &PipelineResourceModel{
		Nodes: []PipelineNodeModel{{
			ID:         types.StringValue("cond1"),
			Type:       types.StringValue("condition"),
			Conditions: types.StringValue(configured),
		}},
	}
	api := &PipelineAPI{
		Name: "p", Nodes: []PipelineNodeAPI{{
			ID:     "cond1",
			IOType: "default",
			Data: PipelineNodeDataAPI{
				NodeType:   "condition",
				Conditions: json.RawMessage(returned),
			},
		}},
	}

	var diags diag.Diagnostics
	r.applyToModel(context.Background(), api, model, &diags)
	if diags.HasError() {
		t.Fatalf("applyToModel: %v", diags.Errors())
	}

	if len(model.Nodes) != 1 {
		t.Fatalf("nodes = %d, want 1", len(model.Nodes))
	}
	got := model.Nodes[0].Conditions.ValueString()
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", got, err)
	}
	if op := doc["or"].([]any)[0].(map[string]any)["operator"]; op != "Contains" {
		t.Errorf("operator = %v, want %q (node took the server's spelling, which is an "+
			"inconsistent result after apply); full document: %s", op, "Contains", got)
	}
}

// TestApplyPipelineToModelKeepsConfiguredLegacyConditionList covers
// openobserve/terraform-provider-openobserve#11: a condition node written as a
// bare list is read back as `{"and": [...]}`, which the server treats as the
// same filter. State has to keep the configured list, or the apply fails with
// an inconsistent result and every later apply fails the same way.
func TestApplyPipelineToModelKeepsConfiguredLegacyConditionList(t *testing.T) {
	const configured = `[{"column":"body","ignore_case":false,"operator":"=","value":"keep"}]`
	const returned = `{"and":[{"column":"body","ignore_case":false,"operator":"=","value":"keep"}]}`

	r := &PipelineResource{}
	model := &PipelineResourceModel{
		Nodes: []PipelineNodeModel{{
			ID:         types.StringValue("filter"),
			Type:       types.StringValue("condition"),
			Conditions: types.StringValue(configured),
		}},
	}
	api := &PipelineAPI{
		Name: "p", Nodes: []PipelineNodeAPI{{
			ID:     "filter",
			IOType: "default",
			Data: PipelineNodeDataAPI{
				NodeType:   "condition",
				Conditions: json.RawMessage(returned),
			},
		}},
	}

	var diags diag.Diagnostics
	r.applyToModel(context.Background(), api, model, &diags)
	if diags.HasError() {
		t.Fatalf("applyToModel: %v", diags.Errors())
	}
	if len(model.Nodes) != 1 {
		t.Fatalf("nodes = %d, want 1", len(model.Nodes))
	}

	var got, want any
	if err := json.Unmarshal([]byte(model.Nodes[0].Conditions.ValueString()), &got); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if err := json.Unmarshal([]byte(configured), &want); err != nil {
		t.Fatalf("unmarshal configured: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("conditions = %s, want the configured list %s (state took the server's "+
			"`and` form, which is an inconsistent result after apply)",
			model.Nodes[0].Conditions.ValueString(), configured)
	}
}

// TestConditionsToModelStillReportsRealRestructuring checks that accepting
// the legacy-list form does not hide a server change that alters the filter.
func TestConditionsToModelStillReportsRealRestructuring(t *testing.T) {
	for _, tc := range []struct{ name, configured, returned string }{
		{
			"or and and together loses the and",
			`{"or":[{"column":"a","operator":"=","value":"1"}],"and":[{"column":"b","operator":"=","value":"2"}]}`,
			`{"or":[{"column":"a","operator":"=","value":"1"}]}`,
		},
		{
			"legacy list is a conjunction, not a disjunction",
			`[{"column":"a","operator":"=","value":"1"}]`,
			`{"or":[{"column":"a","operator":"=","value":"1"}]}`,
		},
		{
			"different condition",
			`[{"column":"a","operator":"=","value":"1"}]`,
			`{"and":[{"column":"a","operator":"=","value":"2"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diags diag.Diagnostics
			got := conditionsToModel(types.StringValue(tc.configured), json.RawMessage(tc.returned), &diags)
			if diags.HasError() {
				t.Fatalf("conditionsToModel: %v", diags.Errors())
			}
			var gotDoc, wantDoc any
			if err := json.Unmarshal([]byte(got.ValueString()), &gotDoc); err != nil {
				t.Fatalf("unmarshal got: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.returned), &wantDoc); err != nil {
				t.Fatalf("unmarshal returned: %v", err)
			}
			if !reflect.DeepEqual(gotDoc, wantDoc) {
				t.Errorf("conditions = %s, want the server's document %s", got.ValueString(), tc.returned)
			}
		})
	}
}

// TestCanonicalConditionListRewritesLegacyListsOnly covers every place a
// condition list can appear, and checks that plain conditions are untouched.
func TestCanonicalConditionListRewritesLegacyListsOnly(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"top-level list", `[{"column":"a"}]`, `{"and":[{"column":"a"}]}`},
		{"empty list", `[]`, `{"and":[]}`},
		{"list inside or", `{"or":[[{"column":"a"}],{"column":"b"}]}`, `{"or":[{"and":[{"column":"a"}]},{"column":"b"}]}`},
		{"list inside and", `{"and":[[{"column":"a"}]]}`, `{"and":[{"and":[{"column":"a"}]}]}`},
		{"list under not", `{"not":[{"column":"a"}]}`, `{"not":{"and":[{"column":"a"}]}}`},
		{"tree untouched", `{"or":[{"and":[{"column":"a"}]},{"not":{"column":"b"}}]}`, `{"or":[{"and":[{"column":"a"}]},{"not":{"column":"b"}}]}`},
		{"plain condition untouched", `{"column":"a","operator":"=","value":"x"}`, `{"column":"a","operator":"=","value":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc, want any
			if err := json.Unmarshal([]byte(tc.in), &doc); err != nil {
				t.Fatalf("unmarshal in: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatalf("unmarshal want: %v", err)
			}
			if got := canonicalConditionList(doc); !reflect.DeepEqual(got, want) {
				t.Errorf("canonical %s\n got %#v\nwant %#v", tc.in, got, want)
			}
		})
	}
}

// Alert conditions go through the same comparison as pipeline condition
// nodes. A pretty-printed legacy list, nested under `or`, has to come back as
// the configured text: the server rewrites the list as an `and` node and
// re-marshals the document, and neither is a change in meaning.
func TestConditionsToModelKeepsConfiguredAlertLegacyList(t *testing.T) {
	t.Parallel()

	configured := "{\n  \"or\": [\n    [{ \"column\": \"level\", \"operator\": \"=\", \"value\": \"error\", \"ignore_case\": false }],\n    { \"column\": \"code\", \"operator\": \">=\", \"value\": 500, \"ignore_case\": false }\n  ]\n}"
	server := json.RawMessage(`{"or":[{"and":[{"column":"level","ignore_case":false,"operator":"=","value":"error"}]},{"column":"code","ignore_case":false,"operator":">=","value":500}]}`)

	var diags diag.Diagnostics
	got := conditionsToModel(types.StringValue(configured), server, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if got.ValueString() != configured {
		t.Errorf("conditionsToModel() = %q, want the configured text %q", got.ValueString(), configured)
	}
}

func TestTruncateKeepsValidUTF8(t *testing.T) {
	t.Parallel()

	if got := truncate("short", 10); got != "short" {
		t.Fatalf("truncate(short) = %q", got)
	}
	if got := truncate("abcdef", 3); got != "abc…" {
		t.Fatalf("truncate(abcdef, 3) = %q", got)
	}

	// The cut at byte 4 falls inside the three-byte rune "世".
	got := truncate("abc世def", 4)
	if !utf8.ValidString(got) {
		t.Fatalf("truncate split a multi-byte rune: %q", got)
	}
	if got != "abc…" {
		t.Fatalf("truncate(abc世def, 4) = %q, want %q", got, "abc…")
	}
}
