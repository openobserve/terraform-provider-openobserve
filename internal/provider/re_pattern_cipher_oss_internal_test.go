package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An open-source server has none of the routes and answers a bare 404; each
// resource says Enterprise is needed rather than "not found".
func TestOpenSourceServerSaysEnterprise(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	client := newClient(srv.URL, "u", "p", "default")

	if _, d := rpCreate(t, &CipherKeyResource{client: client}, localCipherKeyPlan("tf_k", testAesKey(0))); !strings.Contains(rpDiagText(d), "require OpenObserve Enterprise") {
		t.Errorf("cipher key create: %s", rpDiagText(d))
	}
	if _, d := rpImport(t, &CipherKeyResource{client: client}, "tf_k"); !strings.Contains(rpDiagText(d), "require OpenObserve Enterprise") {
		t.Errorf("cipher key import: %s", rpDiagText(d))
	}
	state := regexPatternPlan("tf_p", "", "x")
	state.ID, state.PatternID, state.OrgID = types.StringValue("default/7"), types.StringValue("7"), types.StringValue("default")
	if _, d := rpRead(t, &RegexPatternResource{client: client}, state); !strings.Contains(rpDiagText(d), "require OpenObserve Enterprise") {
		t.Errorf("regex pattern read: %s", rpDiagText(d))
	}
}
