// Package policy evaluates declarative field-based policies against generic
// request attributes and meters their limits in abstract (policy_id, bucket_key)
// buckets. It has no knowledge of transport or specific attribute names.
package policy

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

// AttrLookup is the generic attribute lookup consumed by policy matching and
// bucket key derivation. Any attribute source satisfying this interface works.
type AttrLookup interface {
	Lookup(field string) (any, bool)
}

// Matches reports whether all match conditions of p hold for attrs. An empty
// match list matches every request.
func Matches(p *config.Policy, attrs AttrLookup) bool {
	if p == nil {
		return false
	}
	for i := range p.Match {
		if !matchCondition(&p.Match[i], attrs) {
			return false
		}
	}
	return true
}

func matchCondition(m *config.PolicyMatch, attrs AttrLookup) bool {
	var value any
	var present bool
	if attrs != nil {
		value, present = attrs.Lookup(m.Field)
	}
	switch m.Op {
	case config.PolicyOpExact:
		return present && canonicalScalar(value) == canonicalScalar(m.Value)
	case config.PolicyOpString:
		want, ok := m.Value.(string)
		if !ok {
			return false
		}
		got, ok := value.(string)
		return present && ok && got == want
	case config.PolicyOpBool:
		want, ok := m.Value.(bool)
		if !ok {
			return false
		}
		got, ok := value.(bool)
		return present && ok && got == want
	case config.PolicyOpList:
		if !present {
			return false
		}
		got := canonicalScalar(value)
		for _, item := range m.Values {
			if canonicalScalar(item) == got {
				return true
			}
		}
		return false
	case config.PolicyOpCIDR:
		if !present {
			return false
		}
		addr, ok := parseAddrAttr(value)
		if !ok {
			return false
		}
		for _, prefix := range m.CIDRPrefixes() {
			if prefix.Contains(addr) || (addr.Is4() && prefix.Contains(netip.AddrFrom16(addr.As16()))) {
				return true
			}
		}
		return false
	}
	return false
}

func parseAddrAttr(value any) (netip.Addr, bool) {
	s, ok := value.(string)
	if !ok {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, false
	}
	addr = addr.WithZone("").Unmap()
	return addr, addr.IsValid()
}

func canonicalScalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int8:
		return strconv.FormatInt(int64(x), 10)
	case int16:
		return strconv.FormatInt(int64(x), 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// BucketKey derives a deterministic abstract bucket key from the declared
// group_by fields and their current attribute values. Empty group_by yields a
// single global bucket key. Field order is normalized so equivalent groupings
// produce identical keys.
func BucketKey(fields []string, attrs AttrLookup) string {
	if len(fields) == 0 {
		return "*"
	}
	ordered := append([]string(nil), fields...)
	sort.Strings(ordered)
	parts := make([]string, 0, len(ordered))
	for _, field := range ordered {
		var value any
		var present bool
		if attrs != nil {
			value, present = attrs.Lookup(field)
		}
		if !present {
			parts = append(parts, field+"=<missing>")
			continue
		}
		parts = append(parts, field+"="+strconv.Quote(canonicalScalar(value)))
	}
	return strings.Join(parts, "&")
}
