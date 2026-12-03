package provider

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	geoExceptionMaxEntries = 50
	geoExceptionMaxV4Wide  = 16 // shortest IPv4 prefix length accepted
	geoExceptionMaxV6Wide  = 48 // shortest IPv6 prefix length accepted
)

// validateGeoExceptionEntry checks one geo-blocking exception entry the way
// the API does: an IPv4 or IPv6 address or CIDR, no IPv4-mapped IPv6 form, an
// IPv4 CIDR no wider than /16 and an IPv6 CIDR no wider than /48.
func validateGeoExceptionEntry(entry string) error {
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
	if addr.Is4() && bits < geoExceptionMaxV4Wide {
		return fmt.Errorf("%q is wider than /%d; an IPv4 CIDR must be /%d or narrower", entry, geoExceptionMaxV4Wide, geoExceptionMaxV4Wide)
	}
	if addr.Is6() && bits < geoExceptionMaxV6Wide {
		return fmt.Errorf("%q is wider than /%d; an IPv6 CIDR must be /%d or narrower", entry, geoExceptionMaxV6Wide, geoExceptionMaxV6Wide)
	}
	return nil
}

func parseGeoExceptionEntry(entry string) (addr netip.Addr, bits int, isCIDR bool, err error) {
	if strings.Contains(entry, "/") {
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Addr{}, 0, false, err
		}
		if p.Addr().Zone() != "" {
			return netip.Addr{}, 0, false, fmt.Errorf("zone not allowed")
		}
		return p.Addr(), p.Bits(), true, nil
	}
	a, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Addr{}, 0, false, err
	}
	if a.Zone() != "" {
		return netip.Addr{}, 0, false, fmt.Errorf("zone not allowed")
	}
	return a, 0, false, nil
}

type geoExceptionListValidator struct{}

// geoExceptionEntries validates the geo-blocking exception list: at most 50
// entries, each a valid, narrow enough, non IPv4-mapped address or CIDR.
func geoExceptionEntries() validator.List { return geoExceptionListValidator{} }

func (geoExceptionListValidator) Description(context.Context) string {
	return fmt.Sprintf("at most %d entries, each an IPv4 or IPv6 address or CIDR (IPv4 /%d or narrower, IPv6 /%d or narrower, no IPv4-mapped IPv6)", geoExceptionMaxEntries, geoExceptionMaxV4Wide, geoExceptionMaxV6Wide)
}

func (v geoExceptionListValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (geoExceptionListValidator) ValidateList(ctx context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	elems := req.ConfigValue.Elements()
	if len(elems) > geoExceptionMaxEntries {
		resp.Diagnostics.AddAttributeError(req.Path, "Too many geo-blocking exception entries",
			fmt.Sprintf("The list has %d entries; at most %d are allowed.", len(elems), geoExceptionMaxEntries))
	}
	for i, e := range elems {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		if err := validateGeoExceptionEntry(s.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(req.Path.AtListIndex(i), "Invalid geo-blocking exception entry", err.Error())
		}
	}
}
