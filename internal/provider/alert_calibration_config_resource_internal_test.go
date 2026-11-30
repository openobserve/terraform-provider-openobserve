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

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeAlertCalibration stands in for /api/v2/{org}/alert_calibration/config:
// a GET returns the row (the defaults when unset), a PUT merges the fields it
// carries and refuses unknown ones.
type fakeAlertCalibration struct {
	t    *testing.T
	mu   sync.Mutex
	row  map[string]any
	puts []map[string]any
	// mode is "oss" (no route), "disabled" (deployment switched off) or "".
	mode string
}

func newFakeAlertCalibration(t *testing.T) (*fakeAlertCalibration, *Client) {
	t.Helper()
	f := &fakeAlertCalibration{t: t, row: map[string]any{
		"id": "cfg1", "org": "default", "enabled": true, "frequency_minutes": 1440.0, "window_minutes": 43200.0,
		"created_at": 1, "updated_at": 1,
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeAlertCalibration) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/api/v2/default/alert_calibration/config" {
		http.Error(w, "unexpected path", http.StatusTeapot)
		return
	}
	switch f.mode {
	case "oss":
		http.Error(w, "", http.StatusNotFound)
		return
	case "disabled":
		http.Error(w, `{"code":404,"message":"Alert calibration is disabled (O2_ALERT_CALIBRATION_ENABLED=false)"}`, http.StatusNotFound)
		return
	}
	if r.Method == http.MethodPut {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("PUT body: %v", err)
		}
		for k, v := range body {
			if k != "enabled" && k != "frequency_minutes" && k != "window_minutes" {
				http.Error(w, `{"code":400,"message":"unknown field `+k+`"}`, http.StatusBadRequest)
				return
			}
			f.row[k] = v
		}
		f.puts = append(f.puts, body)
	}
	_ = json.NewEncoder(w).Encode(f.row)
}

func alertCalibrationPlan(enabled bool, freq, window int64) AlertCalibrationConfigResourceModel {
	return AlertCalibrationConfigResourceModel{
		ID:               types.StringUnknown(),
		OrgID:            types.StringUnknown(),
		Enabled:          types.BoolValue(enabled),
		FrequencyMinutes: types.Int64Value(freq),
		WindowMinutes:    types.Int64Value(window),
		ResetOnDestroy:   types.BoolValue(false),
	}
}

func createAlertCalibration(t *testing.T, r *AlertCalibrationConfigResource, plan AlertCalibrationConfigResourceModel) (AlertCalibrationConfigResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	var m AlertCalibrationConfigResourceModel
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	}
	return m, resp.Diagnostics
}

// Create writes every field and adopts the org's config; destroy leaves it
// as it is unless reset_on_destroy is set, and then restores the defaults.
func TestAlertCalibrationConfigCreateAndDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakeAlertCalibration(t)
	r := &AlertCalibrationConfigResource{client: client}
	got, diags := createAlertCalibration(t, r, alertCalibrationPlan(false, 60, 10080))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "default" || got.Enabled.ValueBool() || got.FrequencyMinutes.ValueInt64() != 60 ||
		got.WindowMinutes.ValueInt64() != 10080 {
		t.Errorf("state: %+v", got)
	}
	if p := fake.puts[0]; p["enabled"] != false || p["frequency_minutes"] != 60.0 || p["window_minutes"] != 10080.0 {
		t.Errorf("PUT body: %v", p)
	}

	// By default destroy only drops the resource from state.
	st := tfValue(t, r, got)
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || len(fake.puts) != 1 || fake.row["enabled"] != false {
		t.Fatalf("default delete wrote to the server: %v %v", resp.Diagnostics, fake.puts)
	}

	// A change to reset_on_destroy alone is not sent to the server.
	plan := got
	plan.ResetOnDestroy = types.BoolValue(true)
	ureq, uresp := updateRequest(t, r, plan, got, plan)
	r.Update(context.Background(), ureq, uresp)
	if uresp.Diagnostics.HasError() || len(fake.puts) != 1 {
		t.Fatalf("flag-only update: %v %v", uresp.Diagnostics, fake.puts)
	}
	var updated AlertCalibrationConfigResourceModel
	uresp.Diagnostics.Append(uresp.State.Get(context.Background(), &updated)...)
	if !updated.ResetOnDestroy.ValueBool() {
		t.Fatalf("reset_on_destroy not kept: %+v", updated)
	}

	// The plan of that destroy warns.
	mresp := &resource.ModifyPlanResponse{}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		State: tfValue(t, r, updated),
		Plan:  tfsdk.Plan{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)},
	}, mresp)
	if mresp.Diagnostics.WarningsCount() != 1 {
		t.Errorf("destroy plan warnings: %v", mresp.Diagnostics)
	}

	st = tfValue(t, r, updated)
	resp = &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("delete: %v", resp.Diagnostics)
	}
	if fake.row["enabled"] != true || fake.row["frequency_minutes"] != 1440.0 || fake.row["window_minutes"] != 43200.0 {
		t.Errorf("not reset to defaults: %v", fake.row)
	}
}

// A read takes the server's values, so a change made in the UI is drift.
func TestAlertCalibrationConfigReadAndImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeAlertCalibration(t)
	r := &AlertCalibrationConfigResource{client: client}
	state, diags := createAlertCalibration(t, r, alertCalibrationPlan(true, 1440, 43200))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.row["window_minutes"] = 60.0
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	var got AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
	if resp.Diagnostics.HasError() || got.WindowMinutes.ValueInt64() != 60 {
		t.Errorf("read: %v %+v", resp.Diagnostics, got)
	}

	ir := &resource.ImportStateResponse{State: tfsdk.State{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)}}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "default"}, ir)
	var imp AlertCalibrationConfigResourceModel
	ir.Diagnostics.Append(ir.State.Get(context.Background(), &imp)...)
	if ir.Diagnostics.HasError() || imp.OrgID.ValueString() != "default" || imp.WindowMinutes.ValueInt64() != 60 ||
		!imp.ResetOnDestroy.Equal(types.BoolValue(false)) {
		t.Errorf("import: %v %+v", ir.Diagnostics, imp)
	}
	ir = &resource.ImportStateResponse{State: ir.State}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "default/x"}, ir)
	if !ir.Diagnostics.HasError() {
		t.Errorf("import of a malformed ID succeeded")
	}
}

// The diagnostics name the missing edition and the switched-off flag.
func TestAlertCalibrationConfigUnavailable(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"oss": "Enterprise", "disabled": "O2_ALERT_CALIBRATION_ENABLED"} {
		fake, client := newFakeAlertCalibration(t)
		fake.mode = mode
		r := &AlertCalibrationConfigResource{client: client}
		_, diags := createAlertCalibration(t, r, alertCalibrationPlan(true, 1440, 43200))
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary()+diags.Errors()[0].Detail(), want) {
			t.Errorf("%s: want %q, got %v", mode, want, diags)
		}
	}
}

// While the feature is switched off, a refresh keeps the state and a destroy
// drops it, each with a warning.
func TestAlertCalibrationConfigDeleteWhenDisabled(t *testing.T) {
	t.Parallel()
	fake, client := newFakeAlertCalibration(t)
	r := &AlertCalibrationConfigResource{client: client}
	state, diags := createAlertCalibration(t, r, alertCalibrationPlan(true, 1440, 43200))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.mu.Lock()
	fake.mode = "disabled"
	fake.mu.Unlock()
	state.ResetOnDestroy = types.BoolValue(true)
	st := tfValue(t, r, state)
	rr := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, rr)
	if rr.Diagnostics.HasError() || rr.Diagnostics.WarningsCount() != 1 || rr.State.Raw.IsNull() {
		t.Errorf("read while disabled: %v", rr.Diagnostics)
	}
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
		t.Errorf("delete: %v", resp.Diagnostics)
	}
}
