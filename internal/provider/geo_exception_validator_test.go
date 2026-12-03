package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestValidateGeoExceptionEntry(t *testing.T) {
	tests := []struct {
		entry   string
		wantErr string
	}{
		{entry: "192.0.2.1"},
		{entry: "198.51.100.0/24"},
		{entry: "198.51.0.0/16"},
		{entry: "2001:db8::1"},
		{entry: "2001:db8:1::/48"},
		{entry: "2001:db8::/64"},
		{entry: "", wantErr: "not a valid"},
		{entry: "not-an-ip", wantErr: "not a valid"},
		{entry: "192.0.2.256", wantErr: "not a valid"},
		{entry: "192.0.2.0/33", wantErr: "not a valid"},
		{entry: "192.0.2.1/", wantErr: "not a valid"},
		{entry: "fe80::1%eth0", wantErr: "not a valid"},
		{entry: "198.0.0.0/15", wantErr: "wider than /16"},
		{entry: "0.0.0.0/0", wantErr: "wider than /16"},
		{entry: "2001:db8::/47", wantErr: "wider than /48"},
		{entry: "::/0", wantErr: "wider than /48"},
		{entry: "::ffff:192.0.2.1", wantErr: "IPv4-mapped"},
		{entry: "::FFFF:C000:201", wantErr: "IPv4-mapped"},
		{entry: "::ffff:192.0.2.0/120", wantErr: "IPv4-mapped"},
		{entry: "::ffff:0:0/96", wantErr: "IPv4-mapped"},
	}
	for _, tc := range tests {
		t.Run(tc.entry, func(t *testing.T) {
			err := validateGeoExceptionEntry(tc.entry)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("want error containing %q, got none", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func runGeoExceptionValidator(t *testing.T, l types.List) *validator.ListResponse {
	t.Helper()
	resp := &validator.ListResponse{}
	geoExceptionEntries().ValidateList(context.Background(), validator.ListRequest{
		Path: path.Root("geo_blocking").AtName("geo_exception_ips_or_cidrs"), ConfigValue: l,
	}, resp)
	return resp
}

func TestGeoExceptionListValidator(t *testing.T) {
	list := func(entries ...string) types.List {
		v, _ := types.ListValueFrom(context.Background(), types.StringType, entries)
		return v
	}

	if r := runGeoExceptionValidator(t, types.ListNull(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("null list: %v", r.Diagnostics)
	}
	if r := runGeoExceptionValidator(t, types.ListUnknown(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("unknown list: %v", r.Diagnostics)
	}
	if r := runGeoExceptionValidator(t, list("192.0.2.1", "198.51.100.0/24", "2001:db8::/48")); r.Diagnostics.HasError() {
		t.Fatalf("valid list: %v", r.Diagnostics)
	}

	r := runGeoExceptionValidator(t, list("192.0.2.1", "::ffff:192.0.2.1", "garbage"))
	if got := r.Diagnostics.ErrorsCount(); got != 2 {
		t.Fatalf("want 2 errors, got %d: %v", got, r.Diagnostics)
	}

	var full []string
	for i := 0; i < geoExceptionMaxEntries; i++ {
		full = append(full, fmt.Sprintf("198.51.100.%d", i))
	}
	if r := runGeoExceptionValidator(t, list(full...)); r.Diagnostics.HasError() {
		t.Fatalf("50 entries: %v", r.Diagnostics)
	}
	r = runGeoExceptionValidator(t, list(append(full, "192.0.2.1")...))
	if !r.Diagnostics.HasError() || !strings.Contains(r.Diagnostics[0].Detail(), "at most 50") {
		t.Fatalf("51 entries: %v", r.Diagnostics)
	}
}
