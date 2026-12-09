package provider

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	trustedIPsMaxEntries = 20
	trustedIPsMaxV4Wide  = 16 // shortest IPv4 prefix length accepted
	trustedIPsMaxV6Wide  = 32 // shortest IPv6 prefix length accepted
)

// parseTrustedIPEntry checks one trusted entry the way the API does: an IPv4
// or IPv6 address or CIDR, no IPv4-mapped IPv6 form, an IPv4 CIDR no wider
// than /16 and an IPv6 CIDR no wider than /32. It returns the entry as a
// prefix, a bare address being a single host.
func parseTrustedIPEntry(entry string) (netip.Prefix, error) {
	addr, bits, isCIDR, err := parseGeoExceptionEntry(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not a valid IPv4 or IPv6 address or CIDR", entry)
	}
	if addr.Is4In6() {
		return netip.Prefix{}, fmt.Errorf("%q is an IPv4-mapped IPv6 entry; use the IPv4 form instead", entry)
	}
	if !isCIDR {
		bits = addr.BitLen()
	}
	if addr.Is4() && bits < trustedIPsMaxV4Wide {
		return netip.Prefix{}, fmt.Errorf("%q is wider than /%d; an IPv4 CIDR must be /%d or narrower", entry, trustedIPsMaxV4Wide, trustedIPsMaxV4Wide)
	}
	if addr.Is6() && bits < trustedIPsMaxV6Wide {
		return netip.Prefix{}, fmt.Errorf("%q is wider than /%d; an IPv6 CIDR must be /%d or narrower", entry, trustedIPsMaxV6Wide, trustedIPsMaxV6Wide)
	}
	return netip.PrefixFrom(addr, bits).Masked(), nil
}

type trustedIPsValidator struct{}

// trustedIPsEntries validates the trusted list: at most 20 entries, each a
// valid, narrow enough, non IPv4-mapped address or CIDR, with no host or range
// listed twice.
func trustedIPsEntries() validator.Set { return trustedIPsValidator{} }

func (trustedIPsValidator) Description(context.Context) string {
	return fmt.Sprintf("at most %d entries, each an IPv4 or IPv6 address or CIDR (IPv4 /%d or narrower, IPv6 /%d or narrower, no IPv4-mapped IPv6), none listed twice", trustedIPsMaxEntries, trustedIPsMaxV4Wide, trustedIPsMaxV6Wide)
}

func (v trustedIPsValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (trustedIPsValidator) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	elems := req.ConfigValue.Elements()
	if len(elems) > trustedIPsMaxEntries {
		resp.Diagnostics.AddAttributeError(req.Path, "Too many trusted entries",
			fmt.Sprintf("The list has %d entries; at most %d are allowed.", len(elems), trustedIPsMaxEntries))
	}
	seen := map[netip.Prefix]string{}
	for _, e := range elems {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		p, err := parseTrustedIPEntry(s.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(req.Path.AtSetValue(e), "Invalid trusted entry", err.Error())
			continue
		}
		if first, dup := seen[p]; dup {
			resp.Diagnostics.AddAttributeError(req.Path.AtSetValue(e), "Duplicate trusted entry",
				fmt.Sprintf("%q is the same host or range as %q; list it once.", s.ValueString(), first))
			continue
		}
		seen[p] = s.ValueString()
	}
}
