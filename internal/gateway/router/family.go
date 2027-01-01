package router

import (
	"container/list"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

const (
	HeaderExcludeFamilies = "X-Crabbro-Exclude-Families"
	HeaderOnlyFamilies    = "X-Crabbro-Only-Families"
	HeaderSession         = "X-Crabbro-Session"
)

// ErrInvalidFamilyConstraint marks a malformed or self-contradictory request
// family constraint (HTTP 400).
var ErrInvalidFamilyConstraint = errors.New("invalid family constraint")

// InvalidFamilyConstraintError describes malformed family header syntax or a
// contradictory Only/Exclude pair.
type InvalidFamilyConstraintError struct{ Message string }

func (e *InvalidFamilyConstraintError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	return ErrInvalidFamilyConstraint.Error()
}

func (e *InvalidFamilyConstraintError) Unwrap() error { return ErrInvalidFamilyConstraint }

// ErrFamilyConstraintUnsatisfiable marks a valid family constraint for which
// the selected route has zero configured targets satisfying it (HTTP 422).
var ErrFamilyConstraintUnsatisfiable = errors.New("family_constraint_unsatisfiable")

// FamilyConstraintUnsatisfiableError describes a route with no target in the
// requested family subset.
type FamilyConstraintUnsatisfiableError struct {
	RouteID string
	Message string
}

func (e *FamilyConstraintUnsatisfiableError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	if e != nil && e.RouteID != "" {
		return fmt.Sprintf("no configured target on route %q satisfies the requested model families", e.RouteID)
	}
	return ErrFamilyConstraintUnsatisfiable.Error()
}

func (e *FamilyConstraintUnsatisfiableError) Unwrap() error {
	return ErrFamilyConstraintUnsatisfiable
}

// ErrUpstreamTargetsUnavailable marks a selection whose eligible subset is
// temporarily unavailable due to transient upstream 5xx/transport cooldowns
// (HTTP 503).
var ErrUpstreamTargetsUnavailable = errors.New("eligible upstream targets are temporarily unavailable")

// UpstreamUnavailableError describes transient upstream cooldown rejection.
type UpstreamUnavailableError struct {
	RouteID string
	Reason  string
}

func (e *UpstreamUnavailableError) Error() string {
	if e != nil && e.Reason != "" {
		if e.RouteID != "" {
			return fmt.Sprintf("no eligible targets for route %q: %s", e.RouteID, e.Reason)
		}
		return e.Reason
	}
	return ErrUpstreamTargetsUnavailable.Error()
}

func (e *UpstreamUnavailableError) Unwrap() error { return ErrUpstreamTargetsUnavailable }

// ParseFamilyConstraintHeaders parses X-Crabbro-Only-Families and
// X-Crabbro-Exclude-Families into canonical lowercase family token lists.
func ParseFamilyConstraintHeaders(h http.Header) (only, exclude []string, err error) {
	only, err = parseFamilyHeader(h, HeaderOnlyFamilies)
	if err != nil {
		return nil, nil, err
	}
	exclude, err = parseFamilyHeader(h, HeaderExcludeFamilies)
	if err != nil {
		return nil, nil, err
	}
	if err := validateFamilyConstraints(only, exclude); err != nil {
		return nil, nil, err
	}
	return only, exclude, nil
}

func parseFamilyHeader(h http.Header, name string) ([]string, error) {
	var rawValues []string
	present := false
	for key, values := range h {
		if strings.EqualFold(key, name) {
			present = true
			rawValues = append(rawValues, values...)
			break
		}
	}
	if !present {
		return nil, nil
	}
	if len(rawValues) == 0 {
		return nil, &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s header is empty; expected comma-separated lowercase family tokens", name)}
	}
	seen := make(map[string]bool)
	var out []string
	for _, raw := range rawValues {
		if strings.TrimSpace(raw) == "" {
			return nil, &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s header is empty; expected comma-separated lowercase family tokens", name)}
		}
		for _, part := range strings.Split(raw, ",") {
			token := strings.TrimSpace(part)
			if token == "" || !config.ValidModelFamily(token) {
				return nil, &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s header must contain comma-separated lowercase family tokens", name)}
			}
			if !seen[token] {
				seen[token] = true
				out = append(out, token)
			}
		}
	}
	return out, nil
}

func validateFamilyConstraints(only, exclude []string) error {
	for _, family := range only {
		if !config.ValidModelFamily(family) {
			return &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s must contain lowercase canonical family tokens", HeaderOnlyFamilies)}
		}
	}
	for _, family := range exclude {
		if !config.ValidModelFamily(family) {
			return &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s must contain lowercase canonical family tokens", HeaderExcludeFamilies)}
		}
	}
	if len(only) > 0 && len(exclude) > 0 {
		excluded := make(map[string]bool, len(exclude))
		for _, family := range exclude {
			excluded[family] = true
		}
		fullyNegated := true
		for _, family := range only {
			if !excluded[family] {
				fullyNegated = false
				break
			}
		}
		if fullyNegated {
			return &InvalidFamilyConstraintError{Message: fmt.Sprintf("%s is fully negated by %s", HeaderOnlyFamilies, HeaderExcludeFamilies)}
		}
	}
	return nil
}

// FamilyConstrained reports whether the request carries a model-family filter.
func (s Signals) FamilyConstrained() bool {
	return len(s.OnlyFamilies) > 0 || len(s.ExcludeFamilies) > 0
}

// ValidateFamilyConstraints rejects malformed or self-contradictory constraints.
func (s Signals) ValidateFamilyConstraints() error {
	if s.FamilyConstraintErr != nil {
		var invalid *InvalidFamilyConstraintError
		if errors.As(s.FamilyConstraintErr, &invalid) {
			return invalid
		}
		return &InvalidFamilyConstraintError{Message: s.FamilyConstraintErr.Error()}
	}
	return validateFamilyConstraints(s.OnlyFamilies, s.ExcludeFamilies)
}

// FamilyAllowed applies route targets intersect Only minus Exclude to one model spec.
// Unknown target families fail closed whenever any constraint is present.
func (s Signals) FamilyAllowed(m *config.ModelSpec) bool {
	if !s.FamilyConstrained() {
		return true
	}
	family := m.CanonicalModelFamily()
	if family == "" || !config.ValidModelFamily(family) {
		return false
	}
	if len(s.OnlyFamilies) > 0 {
		found := false
		for _, allowed := range s.OnlyFamilies {
			if family == allowed {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, excluded := range s.ExcludeFamilies {
		if family == excluded {
			return false
		}
	}
	return true
}

// ServedFamilySummary is the deduplicated served-family telemetry for one
// explicit X-Crabbro-Session key.
type ServedFamilySummary struct {
	ServedFamilies []string
	ServedModels   []string
	RequestCount   int64
}

const defaultServedFamilyCap = 4096

type servedSessionFamilies struct {
	sessionKey string
	families   map[string]struct{}
	models     map[string]struct{}
	requests   int64
}

// ServedFamilyStore aggregates successful generative served families and models
// keyed by the explicit X-Crabbro-Session header value. It is a bounded LRU so
// client-supplied session keys cannot grow router memory without limit.
type ServedFamilyStore struct {
	cap      int
	mu       sync.Mutex
	ll       *list.List
	sessions map[string]*list.Element
}

// NewServedFamilyStore creates an empty telemetry store bounded to 4096 sessions.
func NewServedFamilyStore() *ServedFamilyStore {
	return newServedFamilyStore(defaultServedFamilyCap)
}

func newServedFamilyStore(cap int) *ServedFamilyStore {
	if cap <= 0 {
		cap = defaultServedFamilyCap
	}
	return &ServedFamilyStore{
		cap:      cap,
		ll:       list.New(),
		sessions: make(map[string]*list.Element, 128),
	}
}

func (s *ServedFamilyStore) initLocked() {
	if s.cap <= 0 {
		s.cap = defaultServedFamilyCap
	}
	if s.ll == nil {
		s.ll = list.New()
	}
	if s.sessions == nil {
		s.sessions = make(map[string]*list.Element, 128)
	}
}

// Record accumulates one successful generative request.
func (s *ServedFamilyStore) Record(sessionKey, family, model string) {
	if s == nil {
		return
	}
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return
	}
	family = config.CanonicalModelFamily(family)
	if !config.ValidModelFamily(family) {
		family = ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	var entry *servedSessionFamilies
	if elem, ok := s.sessions[key]; ok {
		entry = elem.Value.(*servedSessionFamilies)
		s.ll.MoveToFront(elem)
	} else {
		if s.ll.Len() >= s.cap {
			if back := s.ll.Back(); back != nil {
				old := back.Value.(*servedSessionFamilies)
				delete(s.sessions, old.sessionKey)
				s.ll.Remove(back)
			}
		}
		entry = &servedSessionFamilies{
			sessionKey: key,
			families:   make(map[string]struct{}),
			models:     make(map[string]struct{}),
		}
		s.sessions[key] = s.ll.PushFront(entry)
	}
	entry.requests++
	if family != "" {
		entry.families[family] = struct{}{}
	}
	if model = strings.TrimSpace(model); model != "" {
		entry.models[model] = struct{}{}
	}
}

// Get returns the deduplicated sorted telemetry for sessionKey. Unknown,
// unrecorded, or evicted keys return (zero, false).
func (s *ServedFamilyStore) Get(sessionKey string) (ServedFamilySummary, bool) {
	if s == nil {
		return ServedFamilySummary{}, false
	}
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return ServedFamilySummary{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	elem, ok := s.sessions[key]
	if !ok {
		return ServedFamilySummary{}, false
	}
	s.ll.MoveToFront(elem)
	entry := elem.Value.(*servedSessionFamilies)
	out := ServedFamilySummary{
		ServedFamilies: make([]string, 0, len(entry.families)),
		ServedModels:   make([]string, 0, len(entry.models)),
		RequestCount:   entry.requests,
	}
	for family := range entry.families {
		out.ServedFamilies = append(out.ServedFamilies, family)
	}
	for model := range entry.models {
		out.ServedModels = append(out.ServedModels, model)
	}
	sort.Strings(out.ServedFamilies)
	sort.Strings(out.ServedModels)
	return out, true
}
