package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/opusdns/opusdns-go-client/opusdns"
)

const alreadyAssociatedProblem = `{"type":"about:blank","title":"Registry Policy Error","status":422,"code":"ERROR_REGISTRY_POLICY","detail":"2306: Parameter value policy error: clientTransferProhibited status is already associated"}`

// domainJSONUnlocked is domainJSON as the create response shows it before the
// API's automatic lock job ran.
var domainJSONUnlocked = strings.Replace(domainJSON, `"registry_statuses": ["clientTransferProhibited"]`, `"registry_statuses": []`, 1)

func TestIsTransferLockAlreadySet(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"already associated", &opusdns.APIError{StatusCode: 422, ErrorCode: "ERROR_REGISTRY_POLICY", Message: "2306: Parameter value policy error: clientTransferProhibited status is already associated"}, true},
		{"other status", &opusdns.APIError{StatusCode: 422, ErrorCode: "ERROR_REGISTRY_POLICY", Message: "2306: Parameter value policy error: clientUpdateProhibited status is already associated"}, false},
		{"other policy error", &opusdns.APIError{StatusCode: 422, ErrorCode: "ERROR_REGISTRY_POLICY", Message: "2306: Parameter value policy error: clientTransferProhibited not allowed"}, false},
		{"other status code", &opusdns.APIError{StatusCode: 409, Message: "clientTransferProhibited status is already associated"}, false},
		{"not an API error", errors.New("clientTransferProhibited status is already associated"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := isTransferLockAlreadySet(tc.err); got != tc.want {
			t.Errorf("%s: isTransferLockAlreadySet = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// createDomainForTransferLock runs Create for a registration of example.com
// with the given transfer_lock and returns the stored transfer_lock.
func createDomainForTransferLock(t *testing.T, r *DomainResource, transferLock bool) (bool, resource.CreateResponse) {
	t.Helper()
	ctx := context.Background()
	var sresp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sresp)
	typ := sresp.Schema.Type().TerraformType(ctx)
	plan := objectWithOverrides(t, typ, map[string]tftypes.Value{
		"name":          tftypes.NewValue(tftypes.String, "example.com"),
		"period_value":  tftypes.NewValue(tftypes.Number, 1),
		"period_unit":   tftypes.NewValue(tftypes.String, "y"),
		"create_zone":   tftypes.NewValue(tftypes.Bool, false),
		"transfer":      tftypes.NewValue(tftypes.Bool, false),
		"transfer_lock": tftypes.NewValue(tftypes.Bool, transferLock),
		"renewal_mode":  tftypes.NewValue(tftypes.String, "renew"),
		"contacts": tftypes.NewValue(tftypes.Map{ElementType: tftypes.List{ElementType: tftypes.String}}, map[string]tftypes.Value{
			"registrant": tfStringList("contact_01h45ytscbebyvny4gc8cr8ma2"),
		}),
	})
	resp := resource.CreateResponse{State: tfsdk.State{Schema: sresp.Schema, Raw: tftypes.NewValue(typ, nil)}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: sresp.Schema, Raw: plan}}, &resp)
	if resp.Diagnostics.HasError() {
		return false, resp
	}
	var got bool
	resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root("transfer_lock"), &got)...)
	return got, resp
}

// The automatic lock job ran before the provider's own add: the registry
// answers 2306, the read still lags, and Create must succeed with
// transfer_lock = true.
func TestDomainResource_CreateTransferLockAlreadySet(t *testing.T) {
	client, requests := newRecordingClient(t, func(r recordedRequest) (int, string) {
		switch r.Method {
		case http.MethodPost:
			return 201, domainJSONUnlocked
		case http.MethodPatch:
			return 422, alreadyAssociatedProblem
		default:
			return 200, domainJSONUnlocked
		}
	})
	got, resp := createDomainForTransferLock(t, &DomainResource{client: client}, true)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", resp.Diagnostics)
	}
	if !got {
		t.Errorf("transfer_lock in state = false, want true")
	}
	var methods []string
	for _, r := range requests() {
		methods = append(methods, r.Method)
	}
	if strings.Join(methods, ",") != "POST,PATCH,GET" {
		t.Errorf("requests = %v, want POST,PATCH,GET", methods)
	}
}

// Any other error of the lock update still fails Create.
func TestDomainResource_CreateTransferLockOtherErrorFails(t *testing.T) {
	client, _ := newRecordingClient(t, func(r recordedRequest) (int, string) {
		if r.Method == http.MethodPost {
			return 201, domainJSONUnlocked
		}
		return 422, `{"status":422,"code":"ERROR_REGISTRY_POLICY","detail":"2306: Parameter value policy error: something else"}`
	})
	_, resp := createDomainForTransferLock(t, &DomainResource{client: client}, true)
	if !resp.Diagnostics.HasError() {
		t.Fatal("Create succeeded, want the lock error")
	}
}

// With transfer_lock = false, Create waits for the automatic lock and removes it.
func TestDomainResource_CreateWithoutLockRemovesAutoLock(t *testing.T) {
	defer func(w, i time.Duration) { autoLockWait, autoLockPollInterval = w, i }(autoLockWait, autoLockPollInterval)
	autoLockWait, autoLockPollInterval = time.Second, time.Millisecond

	reads := 0
	client, requests := newRecordingClient(t, func(r recordedRequest) (int, string) {
		switch r.Method {
		case http.MethodPost:
			return 201, domainJSONUnlocked
		case http.MethodGet:
			reads++
			if reads < 2 {
				return 200, domainJSONUnlocked
			}
			return 200, domainJSON
		default:
			return 200, domainJSONUnlocked
		}
	})
	got, resp := createDomainForTransferLock(t, &DomainResource{client: client}, false)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", resp.Diagnostics)
	}
	if got {
		t.Errorf("transfer_lock in state = true, want false")
	}
	reqs := requests()
	last := reqs[len(reqs)-1]
	if last.Method != http.MethodPatch || !strings.Contains(last.Body, `"remove":["clientTransferProhibited"]`) {
		t.Errorf("last request = %s %s, want PATCH removing clientTransferProhibited", last.Method, last.Body)
	}
}

// With transfer_lock = false and a TLD without automatic lock, Create gives up
// waiting and leaves the domain alone.
func TestDomainResource_CreateWithoutLockNoAutoLock(t *testing.T) {
	defer func(w, i time.Duration) { autoLockWait, autoLockPollInterval = w, i }(autoLockWait, autoLockPollInterval)
	autoLockWait, autoLockPollInterval = 20*time.Millisecond, time.Millisecond

	client, requests := newRecordingClient(t, func(r recordedRequest) (int, string) {
		if r.Method == http.MethodPost {
			return 201, domainJSONUnlocked
		}
		return 200, domainJSONUnlocked
	})
	got, resp := createDomainForTransferLock(t, &DomainResource{client: client}, false)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", resp.Diagnostics)
	}
	if got {
		t.Errorf("transfer_lock in state = true, want false")
	}
	for _, r := range requests() {
		if r.Method == http.MethodPatch {
			t.Errorf("unexpected PATCH %s", r.Body)
		}
	}
}
