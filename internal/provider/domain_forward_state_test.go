package provider

import (
	"context"
	"testing"

	"github.com/opusdns/opusdns-go-client/models"
)

// The API returns forward hostnames with a trailing dot (opusdns-api #5820).
// State must hold the dot-less form in both `id` and `hostname`, so that
// `id` equals `hostname` and import IDs match what users write.
func TestDomainForwardState_StripsTrailingDot(t *testing.T) {
	for _, hostname := range []string{"www.example.com.", "www.example.com"} {
		df := &models.DomainForward{Hostname: hostname, Enabled: true}

		var res DomainForwardResourceModel
		if diags := setDomainForwardState(context.Background(), &res, df); diags.HasError() {
			t.Fatalf("resource state for %q: %v", hostname, diags)
		}
		if got := res.ID.ValueString(); got != "www.example.com" {
			t.Errorf("resource id for %q = %q, want %q", hostname, got, "www.example.com")
		}
		if got := res.Hostname.ValueString(); got != "www.example.com" {
			t.Errorf("resource hostname for %q = %q, want %q", hostname, got, "www.example.com")
		}

		var ds DomainForwardDataSourceModel
		if diags := setDomainForwardDataSourceState(context.Background(), &ds, df); diags.HasError() {
			t.Fatalf("data source state for %q: %v", hostname, diags)
		}
		if got := ds.ID.ValueString(); got != "www.example.com" {
			t.Errorf("data source id for %q = %q, want %q", hostname, got, "www.example.com")
		}
		if got := ds.Hostname.ValueString(); got != "www.example.com" {
			t.Errorf("data source hostname for %q = %q, want %q", hostname, got, "www.example.com")
		}
	}
}
