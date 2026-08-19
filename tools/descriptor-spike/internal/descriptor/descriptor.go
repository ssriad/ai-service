// Package descriptor implements the A6 capability descriptor schema, its
// validation rules, and the guards that make SPIKE-01's M7 metric structural.
//
// A6 §4 is the normative schema. Everything here is a faithful encoding of it;
// where this package is stricter, the extra strictness is a spike guard and is
// marked as such.
package descriptor

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Action is the closed, domain-agnostic verb vocabulary from A6 §3.1.
// The set is closed: additions require an ADR.
type Action string

const (
	ActionRetrieve       Action = "retrieve"
	ActionSearch         Action = "search"
	ActionList           Action = "list"
	ActionCreate         Action = "create"
	ActionUpdate         Action = "update"
	ActionDelete         Action = "delete"
	ActionCompute        Action = "compute"
	ActionTransform      Action = "transform"
	ActionValidate       Action = "validate"
	ActionClassify       Action = "classify"
	ActionExtract        Action = "extract"
	ActionSummarize      Action = "summarize"
	ActionGenerate       Action = "generate"
	ActionCompare        Action = "compare"
	ActionAggregate      Action = "aggregate"
	ActionNotify         Action = "notify"
	ActionSchedule       Action = "schedule"
	ActionAuthorize      Action = "authorize"
	ActionMonitor        Action = "monitor"
	ActionInvokeExternal Action = "invoke_external"
)

// ValidActions is the complete vocabulary. Order is stable for reporting.
var ValidActions = []Action{
	ActionRetrieve, ActionSearch, ActionList, ActionCreate,
	ActionUpdate, ActionDelete, ActionCompute, ActionTransform,
	ActionValidate, ActionClassify, ActionExtract, ActionSummarize,
	ActionGenerate, ActionCompare, ActionAggregate, ActionNotify,
	ActionSchedule, ActionAuthorize, ActionMonitor, ActionInvokeExternal,
}

// bannedActions are non-verbs that describe nothing and would become the
// default choice for every author who could not find a real fit (A6 §3.1).
var bannedActions = map[string]bool{
	"process": true, "handle": true, "manage": true,
	"execute": true, "perform": true, "do": true,
}

// SideEffectClass per A6 §4 and 09 §3.3.
type SideEffectClass string

const (
	SideEffectRead           SideEffectClass = "read"
	SideEffectWrite          SideEffectClass = "write"
	SideEffectDestructive    SideEffectClass = "destructive"
	SideEffectExternalEffect SideEffectClass = "external_effect"
)

// Effects carries the opaque symbolic pre- and post-conditions that let the
// planner chain capabilities without any domain knowledge (A6 §3.2).
// Symbols are matched by exact string equality and never interpreted.
type Effects struct {
	Requires []string `yaml:"requires" json:"requires"`
	Produces []string `yaml:"produces" json:"produces"`
}

// Disambiguation is A6 §3.4.1 — the field that separates near-duplicates,
// which is where selection actually fails in a real catalogue.
type Disambiguation struct {
	UseWhen      []string `yaml:"use_when" json:"use_when"`
	DoNotUseWhen []string `yaml:"do_not_use_when" json:"do_not_use_when"`
}

func (d Disambiguation) IsEmpty() bool {
	return len(d.UseWhen) == 0 && len(d.DoNotUseWhen) == 0
}

// Example is an input/output exemplar. Examples feed the embedding and are
// reused as eval fixtures (A6 §3.4).
type Example struct {
	Input  map[string]any `yaml:"input" json:"input"`
	Output map[string]any `yaml:"output" json:"output"`
	Note   string         `yaml:"note,omitempty" json:"note,omitempty"`
}

// Hint carries the planner's budgeting inputs (A6 §4).
type Hint struct {
	Unit    string  `yaml:"unit,omitempty" json:"unit,omitempty"`
	Typical float64 `yaml:"typical,omitempty" json:"typical,omitempty"`
	Maximum float64 `yaml:"maximum,omitempty" json:"maximum,omitempty"`
	P50ms   int     `yaml:"p50_ms,omitempty" json:"p50_ms,omitempty"`
	P99ms   int     `yaml:"p99_ms,omitempty" json:"p99_ms,omitempty"`
}

// Descriptor is the A6 §4 schema.
//
// ID is registry/audit identity only. It is NEVER presented to a model —
// see presenter.Present and the M7 guard.
type Descriptor struct {
	ID      string `yaml:"id" json:"id"`
	Domain  string `yaml:"-" json:"domain"` // assigned at load from the file's domain
	Kind    string `yaml:"kind" json:"kind"`
	Version string `yaml:"version" json:"version"`

	// Layer 1 — structural, deterministic filtering
	Action          Action            `yaml:"action" json:"action"`
	Object          string            `yaml:"object" json:"object"`
	Qualifiers      map[string]string `yaml:"qualifiers,omitempty" json:"qualifiers,omitempty"`
	Effects         Effects           `yaml:"effects" json:"effects"`
	SideEffectClass SideEffectClass   `yaml:"side_effect_class" json:"side_effect_class"`
	Idempotent      bool              `yaml:"idempotent" json:"idempotent"`
	RequiredScopes  []string          `yaml:"required_scopes,omitempty" json:"required_scopes,omitempty"`
	CostHint        *Hint             `yaml:"cost_hint,omitempty" json:"cost_hint,omitempty"`
	LatencyHint     *Hint             `yaml:"latency_hint,omitempty" json:"latency_hint,omitempty"`

	// Layer 2 — semantic, for ranking
	Summary        string         `yaml:"summary" json:"summary"`
	Description    string         `yaml:"description" json:"description"`
	Disambiguation Disambiguation `yaml:"disambiguation,omitempty" json:"disambiguation,omitempty"`
	Tags           []string       `yaml:"tags,omitempty" json:"tags,omitempty"`
	Examples       []Example      `yaml:"examples" json:"examples"`

	// Layer 3 — contractual
	InputSchema  map[string]any `yaml:"input_schema,omitempty" json:"input_schema,omitempty"`
	OutputSchema map[string]any `yaml:"output_schema,omitempty" json:"output_schema,omitempty"`
}

// Sibling reports whether two descriptors share action+object, which is the
// condition that makes Disambiguation mandatory (A6 §5.4).
func (d Descriptor) Sibling(other Descriptor) bool {
	return d.ID != other.ID && d.Action == other.Action && d.Object == other.Object
}

// EmbeddingText is the concatenation embedded for semantic ranking (A6 §8).
// Ablations vary which parts are included, which is why the fields are
// explicit parameters rather than read from a config.
func (d Descriptor) EmbeddingText(includeDisambiguation, includeExamples bool) string {
	var b strings.Builder
	b.WriteString(d.Summary)
	b.WriteString("\n")
	b.WriteString(d.Description)
	if includeDisambiguation && !d.Disambiguation.IsEmpty() {
		b.WriteString("\nUse when: ")
		b.WriteString(strings.Join(d.Disambiguation.UseWhen, "; "))
		b.WriteString("\nDo not use when: ")
		b.WriteString(strings.Join(d.Disambiguation.DoNotUseWhen, "; "))
	}
	if includeExamples {
		for _, ex := range d.Examples {
			if ex.Note != "" {
				b.WriteString("\nExample: ")
				b.WriteString(ex.Note)
			}
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

// Finding is a validation result. Advisory findings do not block admission but
// are reported, because A6 §6's two advisory checks catch the near-duplicate
// failure at authoring time rather than in production.
type Finding struct {
	DescriptorID string
	Rule         string
	Message      string
	Advisory     bool
}

func (f Finding) String() string {
	sev := "ERROR"
	if f.Advisory {
		sev = "advisory"
	}
	return fmt.Sprintf("[%s] %s: %s — %s", sev, f.DescriptorID, f.Rule, f.Message)
}

const (
	maxSummaryLen     = 200
	maxDescriptionLen = 1000
	minExamples       = 2
	maxExamples       = 5
)

// capabilityIDPattern matches the A6 capability-ID shape. Its presence in any
// free-text field is a hard rejection: a descriptor naming a sibling would leak
// an identifier into the planner's input, which is ADR-0000 P17 violated
// through the back door (A6 §3.4.1).
var capabilityIDPattern = regexp.MustCompile(`\bcap_[a-z0-9_.]+|\b[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*@\d`)

// symbolPattern requires namespaced, lowercase, singular-ish symbols.
var symbolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

// Validate applies A6 §6's admission checks to a whole catalogue.
// Cross-descriptor checks (sibling disambiguation, symbol near-duplicates)
// need the full set, which is why this operates on a slice.
func Validate(ds []Descriptor) []Finding {
	var out []Finding
	add := func(id, rule, msg string, advisory bool) {
		out = append(out, Finding{DescriptorID: id, Rule: rule, Message: msg, Advisory: advisory})
	}

	valid := map[Action]bool{}
	for _, a := range ValidActions {
		valid[a] = true
	}

	seenID := map[string]bool{}
	allSymbols := map[string][]string{} // symbol -> descriptor IDs producing or requiring it

	for _, d := range ds {
		if d.ID == "" {
			add("<missing id>", "identity", "descriptor has no id", false)
			continue
		}
		if seenID[d.ID] {
			add(d.ID, "identity", "duplicate descriptor id", false)
		}
		seenID[d.ID] = true

		// --- action ---
		if bannedActions[string(d.Action)] {
			add(d.ID, "action.banned",
				fmt.Sprintf("%q is not a verb; it describes nothing. Split the capability or pick a real action", d.Action), false)
		} else if !valid[d.Action] {
			add(d.ID, "action.unknown",
				fmt.Sprintf("%q is not in the closed vocabulary; valid: %s", d.Action, joinActions()), false)
		}

		// --- object ---
		if d.Object == "" {
			add(d.ID, "object.missing", "object is required", false)
		} else if !symbolPattern.MatchString(d.Object) {
			add(d.ID, "object.format",
				fmt.Sprintf("object %q must be namespaced lowercase, e.g. yourdomain.thing", d.Object), false)
		}

		// --- effect symbols ---
		for _, s := range append(append([]string{}, d.Effects.Requires...), d.Effects.Produces...) {
			if !symbolPattern.MatchString(s) {
				add(d.ID, "effects.format",
					fmt.Sprintf("symbol %q must be namespaced lowercase, e.g. yourdomain.thing", s), false)
			}
			allSymbols[s] = append(allSymbols[s], d.ID)
		}

		// --- side-effect class ---
		switch d.SideEffectClass {
		case SideEffectRead, SideEffectWrite, SideEffectDestructive, SideEffectExternalEffect:
		default:
			add(d.ID, "side_effect_class",
				fmt.Sprintf("%q is not a valid side-effect class", d.SideEffectClass), false)
		}

		// --- natural language ---
		if strings.TrimSpace(d.Summary) == "" {
			add(d.ID, "summary.missing", "summary is required", false)
		} else if len(d.Summary) > maxSummaryLen {
			add(d.ID, "summary.length",
				fmt.Sprintf("summary is %d chars, limit %d", len(d.Summary), maxSummaryLen), false)
		}
		if strings.TrimSpace(d.Description) == "" {
			add(d.ID, "description.missing", "description is required", false)
		} else if len(d.Description) > maxDescriptionLen {
			add(d.ID, "description.length",
				fmt.Sprintf("description is %d chars, limit %d", len(d.Description), maxDescriptionLen), false)
		}

		// --- the P17 back-door check ---
		for field, text := range map[string]string{
			"summary":        d.Summary,
			"description":    d.Description,
			"disambiguation": strings.Join(append(d.Disambiguation.UseWhen, d.Disambiguation.DoNotUseWhen...), " "),
		} {
			if m := capabilityIDPattern.FindString(text); m != "" {
				add(d.ID, "text.capability_name",
					fmt.Sprintf("%s contains what looks like a capability identifier (%q); describe the alternative, never name it", field, m), false)
			}
		}

		// --- examples ---
		if len(d.Examples) < minExamples {
			add(d.ID, "examples.count",
				fmt.Sprintf("%d examples, minimum %d", len(d.Examples), minExamples), false)
		}
		if len(d.Examples) > maxExamples {
			add(d.ID, "examples.count",
				fmt.Sprintf("%d examples, maximum %d", len(d.Examples), maxExamples), true)
		}
	}

	// --- cross-descriptor: sibling disambiguation is mandatory (A6 §5.4) ---
	for i := range ds {
		for j := range ds {
			if i == j || !ds[i].Sibling(ds[j]) {
				continue
			}
			if ds[i].Disambiguation.IsEmpty() {
				add(ds[i].ID, "disambiguation.required",
					fmt.Sprintf("shares action+object with %s but has no disambiguation", ds[j].ID), false)
			}
			break
		}
	}

	// --- advisory: near-duplicate symbols (A6 §6) ---
	out = append(out, nearDuplicateSymbols(allSymbols)...)

	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Advisory != out[b].Advisory {
			return !out[a].Advisory
		}
		return out[a].DescriptorID < out[b].DescriptorID
	})
	return out
}

// nearDuplicateSymbols surfaces symbols that differ only by a common suffix or
// by pluralisation. Chaining depends on exact equality (A6 §3.2), so
// `crm.account` and `crm.account_record` silently fail to chain. This is
// advisory because legitimate near-duplicates exist.
func nearDuplicateSymbols(all map[string][]string) []Finding {
	var out []Finding
	syms := make([]string, 0, len(all))
	for s := range all {
		syms = append(syms, s)
	}
	sort.Strings(syms)

	for i := 0; i < len(syms); i++ {
		for j := i + 1; j < len(syms); j++ {
			if !likelyDuplicate(syms[i], syms[j]) {
				continue
			}
			out = append(out, Finding{
				DescriptorID: strings.Join(all[syms[i]], ","),
				Rule:         "symbols.near_duplicate",
				Message: fmt.Sprintf("%q and %q look like the same thing; chaining requires exact equality",
					syms[i], syms[j]),
				Advisory: true,
			})
		}
	}
	return out
}

func likelyDuplicate(a, b string) bool {
	if a == b {
		return false
	}
	norm := func(s string) string {
		s = strings.TrimSuffix(s, "s")
		for _, suf := range []string{"_record", "_rec", "_data", "_info", "_item", "_entry"} {
			s = strings.TrimSuffix(s, suf)
		}
		return s
	}
	return norm(a) == norm(b)
}

// HasErrors reports whether any finding blocks admission.
func HasErrors(fs []Finding) bool {
	for _, f := range fs {
		if !f.Advisory {
			return true
		}
	}
	return false
}

func joinActions() string {
	s := make([]string, len(ValidActions))
	for i, a := range ValidActions {
		s[i] = string(a)
	}
	return strings.Join(s, ", ")
}
