package models

import (
	"fmt"
	"net/netip"
)

// maxL4ClientIPRuleEntries bounds each of the allow and deny lists.
const maxL4ClientIPRuleEntries = 100

// L4ClientIPRules are the client IP allow and deny lists of an L4 (tcp/udp)
// route. A denied address is rejected even when the allow list covers it.
type L4ClientIPRules struct {
	Allow []string `json:"allow,omitempty"` // CIDRs
	Deny  []string `json:"deny,omitempty"`  // CIDRs
}

// IsEmpty reports whether there is no rule. A nil receiver is empty.
func (r *L4ClientIPRules) IsEmpty() bool {
	return r == nil || (len(r.Allow) == 0 && len(r.Deny) == 0)
}

// Normalize validates the lists and rewrites each entry to its canonical CIDR
// form (a bare address becomes /32 or /128, host bits are cleared). It rejects
// a list of more than 100 entries, a duplicate, and an entry in both lists.
// On error the receiver is left unchanged. A nil receiver is valid.
func (r *L4ClientIPRules) Normalize() error {
	if r == nil {
		return nil
	}
	allow, allowed, err := normalizeCIDRList("allow", r.Allow)
	if err != nil {
		return err
	}
	deny, _, err := normalizeCIDRList("deny", r.Deny)
	if err != nil {
		return err
	}
	for _, cidr := range deny {
		if allowed[cidr] {
			return fmt.Errorf("%s is in both allow and deny", cidr)
		}
	}
	r.Allow, r.Deny = allow, deny
	return nil
}

// normalizeCIDRList returns the canonical form of entries and the set of them.
func normalizeCIDRList(list string, entries []string) ([]string, map[string]bool, error) {
	if len(entries) > maxL4ClientIPRuleEntries {
		return nil, nil, fmt.Errorf("%s accepts at most %d entries", list, maxL4ClientIPRuleEntries)
	}
	var out []string
	seen := make(map[string]bool, len(entries))
	for i, entry := range entries {
		prefix, err := parseCIDROrAddr(entry)
		if err != nil {
			return nil, nil, fmt.Errorf("%s[%d]: %q is not an IP address or CIDR", list, i, entry)
		}
		cidr := prefix.Masked().String()
		if seen[cidr] {
			return nil, nil, fmt.Errorf("%s[%d]: duplicate entry %s", list, i, cidr)
		}
		seen[cidr] = true
		out = append(out, cidr)
	}
	return out, seen, nil
}

// parseCIDROrAddr parses a CIDR, or a bare address as a single-host prefix.
// Zoned IPv6 addresses are rejected.
func parseCIDROrAddr(s string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(s); err == nil {
		return prefix, nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("zone is not allowed: %q", s)
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}
