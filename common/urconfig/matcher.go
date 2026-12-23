package urconfig

import "strings"

// DomainMatcher evaluates hostnames against suffix, exact ("full:"), and
// substring ("keyword:") domain rules.
type DomainMatcher struct {
	exact    map[string]struct{}
	suffixes []string
	keywords []string
}

// NewDomainMatcher compiles a list of domain rules into an immutable matcher.
func NewDomainMatcher(rules []string) *DomainMatcher {
	cleaned := CleanDomains(rules)
	m := &DomainMatcher{
		exact: make(map[string]struct{}),
	}
	for _, r := range cleaned {
		switch {
		case strings.HasPrefix(r, "full:"):
			v := strings.TrimPrefix(r, "full:")
			if v != "" {
				m.exact[v] = struct{}{}
			}
		case strings.HasPrefix(r, "keyword:"):
			v := strings.TrimPrefix(r, "keyword:")
			if v != "" {
				m.keywords = append(m.keywords, v)
			}
		default:
			if r != "" {
				m.suffixes = append(m.suffixes, r)
			}
		}
	}
	return m
}

// Empty reports whether no rules are configured.
func (m *DomainMatcher) Empty() bool {
	if m == nil {
		return true
	}
	return len(m.exact) == 0 && len(m.suffixes) == 0 && len(m.keywords) == 0
}

// Match returns true if host matches any configured rule.
func (m *DomainMatcher) Match(host string) bool {
	if m == nil {
		return false
	}
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if _, ok := m.exact[h]; ok {
		return true
	}
	for _, s := range m.suffixes {
		if h == s || (len(h) > len(s) && strings.HasSuffix(h, "."+s)) {
			return true
		}
	}
	for _, kw := range m.keywords {
		if strings.Contains(h, kw) {
			return true
		}
	}
	return false
}
