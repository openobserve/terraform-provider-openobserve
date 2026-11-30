package provider

import (
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The test binary does not wait real intervals for a lagging registry.
func init() {
	regexPatternPoll = time.Millisecond
	regexPatternSettle = 500 * time.Millisecond
	regexPatternUsageSettle = 200 * time.Millisecond
	regexPatternReadSettle = 100 * time.Millisecond
}

// While the server's registry has not caught up with a new pattern, the
// association write is retried, a read falls back to the list, and a delete
// is retried rather than taken as done.
func TestRegexPatternRegistryLag(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.lag["700"] = 3
	if _, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion")); d.HasError() {
		t.Fatalf("association create must wait for the registry: %s", rpDiagText(d))
	}
	if n := len(fake.assocs["logs/app"]); n != 1 {
		t.Fatalf("want the association stored once, got %d", n)
	}
	delete(fake.assocs, "logs/app")

	pr := &RegexPatternResource{client: r.client}
	state := regexPatternPlan("tf_p", "", `\d+`)
	state.ID, state.PatternID, state.OrgID = types.StringValue("default/700"), types.StringValue("700"), types.StringValue("default")
	fake.lag["700"] = 1
	st, d := rpRead(t, pr, state)
	if d.HasError() || st.Raw.IsNull() {
		t.Fatalf("a pattern the registry does not know yet must stay in state: %s", rpDiagText(d))
	}
	fake.lag["700"] = 2
	if d := rpDelete(t, pr, state); d.HasError() {
		t.Fatalf("delete: %s", rpDiagText(d))
	}
	if _, ok := fake.patterns["700"]; ok {
		t.Errorf("a delete answered 'not found' by a lagging registry must be retried until it deletes")
	}
}

// An association whose pattern is gone from the database is gone too.
func TestStreamPatternAssociationDeleteWithPatternGone(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	delete(fake.patterns, "700")
	state := assocPlan("700", "Redact", "AtIngestion")
	state.ID, state.OrgID, state.PatternName = types.StringValue("default/logs/app/message/700"), types.StringValue("default"), types.StringValue("tf_p")
	if d := rpDelete(t, r, state); d.HasError() {
		t.Fatalf("delete: %s", rpDiagText(d))
	}
}
