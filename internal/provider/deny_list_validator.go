package provider

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	denyListMaxEntries = 1000
	denyListMaxV4Wide  = 8  // shortest IPv4 prefix length accepted
	denyListMaxV6Wide  = 32 // shortest IPv6 prefix length accepted
)

// validateDenyListEntry checks one deny list entry the way the API does: an
// IPv4 or IPv6 address or CIDR, never the whole address space, no IPv4-mapped
// IPv6 form, an IPv4 CIDR no wider than /8 and an IPv6 CIDR no wider than /32.
func validateDenyListEntry(entry string) error {
	addr, bits, isCIDR, err := parseGeoExceptionEntry(entry)
	if err != nil {
		return fmt.Errorf("%q is not a valid IPv4 or IPv6 address or CIDR", entry)
	}
	if addr.Is4In6() {
		return fmt.Errorf("%q is an IPv4-mapped IPv6 entry; use the IPv4 form instead", entry)
	}
	if !isCIDR {
		return nil
	}
	if bits == 0 && (addr == netip.IPv4Unspecified() || addr == netip.IPv6Unspecified()) {
		return fmt.Errorf("%q would block every address", entry)
	}
	if addr.Is4() && bits < denyListMaxV4Wide {
		return fmt.Errorf("%q is wider than /%d; an IPv4 CIDR must be /%d or narrower", entry, denyListMaxV4Wide, denyListMaxV4Wide)
	}
	if addr.Is6() && bits < denyListMaxV6Wide {
		return fmt.Errorf("%q is wider than /%d; an IPv6 CIDR must be /%d or narrower", entry, denyListMaxV6Wide, denyListMaxV6Wide)
	}
	return nil
}

type denyListValidator struct{}

// denyListEntries validates the cluster deny list: at most 1000 entries, each
// a valid, narrow enough, non IPv4-mapped address or CIDR.
func denyListEntries() validator.Set { return denyListValidator{} }

func (denyListValidator) Description(context.Context) string {
	return fmt.Sprintf("at most %d entries, each an IPv4 or IPv6 address or CIDR (IPv4 /%d or narrower, IPv6 /%d or narrower, no IPv4-mapped IPv6)", denyListMaxEntries, denyListMaxV4Wide, denyListMaxV6Wide)
}

func (v denyListValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (denyListValidator) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	elems := req.ConfigValue.Elements()
	if len(elems) > denyListMaxEntries {
		resp.Diagnostics.AddAttributeError(req.Path, "Too many deny list entries",
			fmt.Sprintf("The list has %d entries; at most %d are allowed.", len(elems), denyListMaxEntries))
	}
	for _, e := range elems {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		if err := validateDenyListEntry(s.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(req.Path.AtSetValue(e), "Invalid deny list entry", err.Error())
		}
	}
}
