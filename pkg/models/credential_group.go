package models

import (
	"fmt"
	"sort"
	"strings"
)

// MaxCredentialGroupMembers mirrors MaxGroupMembers (group.go) and caps
// the number of member credential IDs a group may hold.
const MaxCredentialGroupMembers = 16

// CredentialGroupConfig is a named, same-provider bundle of existing
// credentials. Management-only entity; flattened at model resolution.
//
// MemberShares is the OPTIONAL internal split (credential-group internal
// shares, 2026-12-13). nil = legacy (w_i = W_ref per member, aggregate
// W_ref × N, byte-identical to v213); non-nil empty = explicitly cleared;
// populated = shares mode (w_i = W_ref × S_i / Σ, aggregate W_ref).
// The pointer preserves the nil-vs-empty distinction at the API layer;
// storage collapses both to SQL NULL.
type CredentialGroupConfig struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Provider     string          `json:"provider"`
	Members      []string        `json:"members"`
	MemberShares *map[string]int `json:"member_shares,omitempty"`
	CreatedAt    string          `json:"created_at"`
	UpdatedAt    string          `json:"updated_at"`
}

// Sentinels (all *ConfigError so errors.Is works).
var (
	ErrCredentialGroupNotFound         = &ConfigError{"credential group not found"}
	ErrCredentialGroupDuplicate        = &ConfigError{"credential group already exists"}
	ErrCredentialGroupInUse            = &ConfigError{"credential group is in use by one or more models"}
	ErrCredentialGroupMemberNotFound   = &ConfigError{"credential group member not found"}
	ErrCredentialGroupProviderMismatch = &ConfigError{"credential group member provider mismatch"}
	ErrCredentialGroupMemberDuplicate  = &ConfigError{"duplicate credential group member"}
	ErrCredentialGroupMemberEmpty      = &ConfigError{"credential group member id is empty"}
	// ErrCredentialGroupSharesInvalid is the SIBLING sentinel of the
	// member-share contract (NOT a member of the weight contract —
	// the two stay distinct; the only bridge is the flatten seam).
	// Every share validation error wraps it so the API layer maps the
	// rejection to 400 via errors.Is (A-9).
	ErrCredentialGroupSharesInvalid = &ConfigError{"credential group shares invalid"}
)

// ValidateCredentialGroup validates a group against the collection rules
// G-1..G-9. credLookup may be nil (then member-existence checks are
// skipped) or a function/map/slice normalised internally.
func ValidateCredentialGroup(g CredentialGroupConfig, credLookup interface{}) error {
	if g.ID == "" {
		return fmt.Errorf("credential group id cannot be empty")
	}
	if g.Name == "" {
		return fmt.Errorf("credential group name cannot be empty")
	}
	// G-3 provider
	ok := false
	for _, p := range ValidProviderNames() {
		if strings.EqualFold(p, g.Provider) {
			ok = true
			break
		}
	}
	if !ok {
		return fmt.Errorf("credential group provider %q is not valid", g.Provider)
	}
	if len(g.Members) > MaxCredentialGroupMembers {
		return fmt.Errorf("credential group members exceed max of %d", MaxCredentialGroupMembers)
	}
	// duplicates + empty
	seen := make(map[string]bool)
	for _, m := range g.Members {
		if m == "" {
			return ErrCredentialGroupMemberEmpty
		}
		if seen[m] {
			return ErrCredentialGroupMemberDuplicate
		}
		seen[m] = true
	}
	// credLookup normalise
	lookup := toCredLookup(credLookup)
	if lookup != nil {
		for _, m := range g.Members {
			c := lookup(m)
			if c == nil {
				return ErrCredentialGroupMemberNotFound
			}
			if !strings.EqualFold(c.Provider, g.Provider) {
				return ErrCredentialGroupProviderMismatch
			}
		}
	}
	return nil
}

// ValidateCredentialRefs validates model credential refs (R-1..R-7).
// groups/creds may be slices or maps. kind is optional (variadic);
// empty defaults to "chat" (groups allowed).
func ValidateCredentialRefs(refs []CredentialRef, groups interface{}, creds interface{}, kind ...string) error {
	gm := toGroupMap(groups)
	cm := toCredMap(creds)

	k := ""
	if len(kind) > 0 {
		k = kind[0]
	}
	// R-5: the non-chat kinds forbid group refs. The kinds are the
	// package's OWN constants — a literal here can drift from
	// config.go's constants and silently STOP firing (the "imggen"
	// literal matched NO kind in this repo; the image-generation kind
	// is KindImageGen == "image-gen").
	nonChat := k == KindDecision || k == KindImageGen || k == KindGroup

	// R-1 exact one of direct/group
	for idx, ref := range refs {
		if ref.CredentialID != "" && ref.GroupID != "" {
			return fmt.Errorf("credentials[%d]: both credential_id and group_id set", idx)
		}
		if ref.CredentialID == "" && ref.GroupID == "" {
			return fmt.Errorf("credentials[%d]: neither credential_id nor group_id set", idx)
		}
	}

	// primary provider
	primaryProvider := ""
	if len(refs) > 0 {
		if refs[0].IsGroupRef() {
			if g, ok := gm[refs[0].GroupID]; ok {
				primaryProvider = strings.ToLower(g.Provider)
			}
		} else {
			if c, ok := cm[refs[0].CredentialID]; ok {
				primaryProvider = strings.ToLower(c.Provider)
			}
		}
	}

	expanded := 0
	for idx, ref := range refs {
		if ref.Weight <= 0 {
			id := ref.CredentialID
			if ref.IsGroupRef() {
				id = ref.GroupID
			}
			return fmt.Errorf("credentials[%d] (%s): weight must be > 0, got %d", idx, id, ref.Weight)
		}
		if ref.IsGroupRef() {
			if nonChat {
				return fmt.Errorf("credentials[%d]: credential group refs not allowed for kind %q", idx, k)
			}
			g, ok := gm[ref.GroupID]
			if !ok {
				return fmt.Errorf("credentials[%d]: credential group %q not found", idx, ref.GroupID)
			}
			// provider match
			if primaryProvider != "" && strings.ToLower(g.Provider) != primaryProvider {
				return ErrCredentialGroupProviderMismatch
			}
			if len(g.Members) == 0 {
				// empty group contributes nothing; allowed (legacy degrade)
				continue
			}
			expanded += len(g.Members)
		} else {
			c, ok := cm[ref.CredentialID]
			if !ok {
				return fmt.Errorf("credentials[%d]: credential %q not found", idx, ref.CredentialID)
			}
			if primaryProvider != "" && strings.ToLower(c.Provider) != primaryProvider {
				return fmt.Errorf("credentials[%d] (credential_id=%q) provider %q does not match primary provider", idx, ref.CredentialID, c.Provider)
			}
			expanded++
		}
	}
	// R-4 expanded <= MaxCredentialRefs (16). Empty expanded (all empty groups) allowed.
	if expanded > MaxCredentialRefs {
		return fmt.Errorf("credentials expanded length %d exceeds max of %d", expanded, MaxCredentialRefs)
	}
	return nil
}

// MaxCredentialGroupShare is the ceiling for a single member share
// (arch §2.2): 0 ≤ S_i ≤ 1e9 keeps Σ ≤ 16 × 1e9 finite and the minimum
// effective ratio ~200 orders of magnitude above float64's smallest
// subnormal.
const MaxCredentialGroupShare = 1_000_000_000

// ValidateCredentialGroupShares validates the OPTIONAL member-share map
// (credential-group internal shares, arch §2.2). It is the SIBLING of
// ValidateCredentialRefs — the two contracts stay distinct (§2.5); this
// validator NEVER extends or reuses the weight gate.
//
//   - nil map      ⇒ OK (legacy — no shares configured)
//   - empty map    ⇒ OK (explicitly cleared)
//   - populated    ⇒ range 0..1e9, exact cover of the CURRENT members,
//     Σ > 0 (0 is a legal parked member; all-zero is refused).
//
// Evaluation ORDER is fixed so multi-violation input yields a
// DETERMINISTIC message:
//
//	(1) range/ceiling      — iterates the ORDERED g.Members slice
//	(2) unknown member     — iterates the SORTED share-map KEYS (Go map
//	                          iteration order is random; 2+ unknown keys
//	                          would otherwise break determinism)
//	(3) exact cover        — iterates the ORDERED g.Members slice
//	(4) sum zero
//
// Every error wraps ErrCredentialGroupSharesInvalid with ": %w" so
// errors.Is maps it to 400.
func ValidateCredentialGroupShares(g CredentialGroupConfig) error {
	if g.MemberShares == nil {
		return nil // legacy — no shares configured
	}
	shares := *g.MemberShares
	if len(shares) == 0 {
		return nil // explicitly cleared
	}

	// (1) range/ceiling — over the ORDERED members. A member with NO
	// configured key reads as 0, which is in range (a missing key is
	// the cover check's business, not the range check's).
	for _, member := range g.Members {
		s, ok := shares[member]
		if !ok {
			continue
		}
		if s < 0 {
			return fmt.Errorf("credential group share for member %q must be >= 0, got %d: %w", member, s, ErrCredentialGroupSharesInvalid)
		}
		if s > MaxCredentialGroupShare {
			return fmt.Errorf("credential group share for member %q must be <= %d, got %d: %w", member, MaxCredentialGroupShare, s, ErrCredentialGroupSharesInvalid)
		}
	}

	// (2) unknown member — over the SORTED share-map keys so the
	// message is deterministic when several keys are unknown.
	memberSet := make(map[string]bool, len(g.Members))
	for _, member := range g.Members {
		memberSet[member] = true
	}
	unknownKeys := make([]string, 0, len(shares))
	for key := range shares {
		if !memberSet[key] {
			unknownKeys = append(unknownKeys, key)
		}
	}
	sort.Strings(unknownKeys)
	if len(unknownKeys) > 0 {
		return fmt.Errorf("credential group shares reference unknown member %q: %w", unknownKeys[0], ErrCredentialGroupSharesInvalid)
	}

	// (3) exact cover — every CURRENT member must have a configured
	// share (all-or-nothing; a partial map would make "shares are set"
	// ambiguous and the mode flip silent).
	for _, member := range g.Members {
		if _, ok := shares[member]; !ok {
			return fmt.Errorf("credential group member %q is missing a share (shares must cover exactly the current members): %w", member, ErrCredentialGroupSharesInvalid)
		}
	}

	// (4) sum zero — all-zero is refused AT THE API (never reaches a
	// selector; the nil-selector black hole is unreachable from stored
	// config). int64 accumulation: ≤ 16 members × 1e9 cannot overflow.
	sum := int64(0)
	for _, member := range g.Members {
		sum += int64(shares[member])
	}
	if sum == 0 {
		return fmt.Errorf("credential group shares sum to zero — at least one member must have a share > 0: %w", ErrCredentialGroupSharesInvalid)
	}
	return nil
}

// CloneMemberShares deep-copies a domain share pointer (nil stays nil;
// non-nil yields a NEW map holding every key — the copy NEVER aliases
// the source, and an empty non-nil source yields a new empty non-nil
// map so the nil-vs-empty distinction survives every copy). A shared
// map between two cache owners is a data race and a stale cache —
// EVERY copy site in the tree goes through this ONE helper.
func CloneMemberShares(src *map[string]int) *map[string]int {
	if src == nil {
		return nil
	}
	dst := make(map[string]int, len(*src))
	for k, v := range *src {
		dst[k] = v
	}
	return &dst
}

// --- helpers ---

func toCredLookup(v interface{}) func(string) *CredentialConfig {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case func(string) *CredentialConfig:
		return t
	case func(string) (*CredentialConfig, bool):
		return func(id string) *CredentialConfig {
			c, _ := t(id)
			return c
		}
	case map[string]CredentialConfig:
		return func(id string) *CredentialConfig {
			if c, ok := t[id]; ok {
				cc := c
				return &cc
			}
			return nil
		}
	case map[string]*CredentialConfig:
		return func(id string) *CredentialConfig { return t[id] }
	case []CredentialConfig:
		m := make(map[string]CredentialConfig)
		for _, c := range t {
			m[c.ID] = c
		}
		return func(id string) *CredentialConfig {
			if c, ok := m[id]; ok {
				cc := c
				return &cc
			}
			return nil
		}
	}
	return nil
}

func toGroupMap(v interface{}) map[string]CredentialGroupConfig {
	out := make(map[string]CredentialGroupConfig)
	if v == nil {
		return out
	}
	switch t := v.(type) {
	case map[string]CredentialGroupConfig:
		for k, val := range t {
			out[k] = val
		}
	case map[string]*CredentialGroupConfig:
		for k, val := range t {
			if val != nil {
				out[k] = *val
			}
		}
	case []CredentialGroupConfig:
		for _, g := range t {
			out[g.ID] = g
		}
	}
	return out
}

func toCredMap(v interface{}) map[string]CredentialConfig {
	out := make(map[string]CredentialConfig)
	if v == nil {
		return out
	}
	switch t := v.(type) {
	case map[string]CredentialConfig:
		for k, val := range t {
			out[k] = val
		}
	case map[string]*CredentialConfig:
		for k, val := range t {
			if val != nil {
				out[k] = *val
			}
		}
	case []CredentialConfig:
		for _, c := range t {
			out[c.ID] = c
		}
	}
	return out
}
