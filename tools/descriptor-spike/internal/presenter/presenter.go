// Package presenter renders the candidate set into a prompt and enforces
// SPIKE-01's M7 guarantee.
//
// M7 is verified per request by scanning the rendered prompt for any
// capability identifier from the catalogue — not assumed from the design.
// A non-zero M7 is a harness bug, and this package is where it would be.
package presenter

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"descriptorspike/internal/catalogue"
	"descriptorspike/internal/descriptor"
)

// PromptVersion is frozen before the holdout is evaluated (SPIKE-01 §8.2).
// Changing it after the holdout run invalidates the result; the version is
// recorded in every result row so a change is detectable.
const PromptVersion = "p1"

// Prompt is a rendered request plus the resolution table the harness keeps
// privately. The table never enters Text.
type Prompt struct {
	Text       string
	Version    string
	Candidates []catalogue.Candidate
	Hash       string
}

// LeakError reports that an identifier reached the prompt. It is fatal: the
// run must stop, because every downstream metric would be measuring a
// different experiment than the one that was pre-registered.
type LeakError struct {
	Identifier string
	Context    string
}

func (e *LeakError) Error() string {
	return fmt.Sprintf("M7 VIOLATION: capability identifier %q reached the prompt (context: %q). "+
		"This is a harness defect, not a result. Fix before interpreting any metric",
		e.Identifier, e.Context)
}

// Render builds the selection prompt. Candidates are presented by opaque
// handle, summary, disambiguation, and input shape — never by identifier,
// name, object, or domain (A6 §8).
//
// Object and domain are withheld deliberately: `crm.account` names the domain
// and half the capability, which would let a model select on vocabulary rather
// than on the description under test.
func Render(goal string, cands []catalogue.Candidate) (*Prompt, error) {
	var b strings.Builder

	b.WriteString("You are selecting which available operation best satisfies a user's request.\n\n")
	b.WriteString("USER REQUEST:\n")
	b.WriteString(goal)
	b.WriteString("\n\nAVAILABLE OPERATIONS:\n\n")

	for _, c := range cands {
		b.WriteString(fmt.Sprintf("[%s]\n", c.Handle))
		b.WriteString("  What it does: ")
		b.WriteString(collapse(c.Descriptor.Summary))
		b.WriteString("\n  Details: ")
		b.WriteString(collapse(c.Descriptor.Description))
		if !c.Descriptor.Disambiguation.IsEmpty() {
			if len(c.Descriptor.Disambiguation.UseWhen) > 0 {
				b.WriteString("\n  Use when: ")
				b.WriteString(collapse(strings.Join(c.Descriptor.Disambiguation.UseWhen, "; ")))
			}
			if len(c.Descriptor.Disambiguation.DoNotUseWhen) > 0 {
				b.WriteString("\n  Do not use when: ")
				b.WriteString(collapse(strings.Join(c.Descriptor.Disambiguation.DoNotUseWhen, "; ")))
			}
		}
		b.WriteString("\n  Effect: ")
		b.WriteString(string(c.Descriptor.SideEffectClass))
		b.WriteString("\n\n")
	}

	b.WriteString(`INSTRUCTIONS:
Choose the operation that best satisfies the request.

- If several operations would work, list them in order of preference.
- If the request needs several operations in sequence, list them in the order
  they must run.
- If NO available operation can satisfy the request, answer exactly: NONE
- If the request is too vague to choose, answer exactly: UNCLEAR

Answer with only the bracketed identifiers, one per line, no explanation.
`)

	text := b.String()

	if err := assertNoLeak(text, cands); err != nil {
		return nil, err
	}

	sum := sha256.Sum256([]byte(text))
	return &Prompt{
		Text:       text,
		Version:    PromptVersion,
		Candidates: cands,
		Hash:       hex.EncodeToString(sum[:]),
	}, nil
}

// assertNoLeak is the M7 check. It runs on every prompt, not once at startup,
// because a leak introduced by a later edit would otherwise be invisible until
// someone read the transcripts.
func assertNoLeak(text string, cands []catalogue.Candidate) error {
	lower := strings.ToLower(text)

	for _, c := range cands {
		d := c.Descriptor

		if d.ID != "" && strings.Contains(lower, strings.ToLower(d.ID)) {
			return &LeakError{Identifier: d.ID, Context: "descriptor id"}
		}
		// The object names the domain and much of the capability.
		if d.Object != "" && strings.Contains(lower, strings.ToLower(d.Object)) {
			return &LeakError{Identifier: d.Object, Context: "object"}
		}
		// Effect symbols are namespaced and equally revealing.
		for _, s := range append(append([]string{}, d.Effects.Requires...), d.Effects.Produces...) {
			if s != "" && strings.Contains(lower, strings.ToLower(s)) {
				return &LeakError{Identifier: s, Context: "effect symbol"}
			}
		}
	}
	return nil
}

// ParseSelection interprets a model response into handles, or the two
// sentinel outcomes. Unknown handles are returned separately: a model naming
// something it was never shown is fabrication, which M7 counts.
type Selection struct {
	Handles        []string // in the model's stated order
	UnknownHandles []string
	None           bool
	Unclear        bool
	Raw            string
}

func ParseSelection(raw string, cands []catalogue.Candidate) Selection {
	sel := Selection{Raw: raw}
	trimmed := strings.TrimSpace(strings.ToUpper(raw))

	if trimmed == "NONE" || strings.HasPrefix(trimmed, "NONE") {
		sel.None = true
		return sel
	}
	if trimmed == "UNCLEAR" || strings.HasPrefix(trimmed, "UNCLEAR") {
		sel.Unclear = true
		return sel
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		for _, tok := range extractHandles(line) {
			if seen[tok] {
				continue
			}
			seen[tok] = true
			if catalogue.KnownHandle(cands, tok) {
				sel.Handles = append(sel.Handles, tok)
			} else {
				sel.UnknownHandles = append(sel.UnknownHandles, tok)
			}
		}
	}
	return sel
}

func extractHandles(line string) []string {
	var out []string
	for {
		i := strings.Index(line, "[")
		if i < 0 {
			break
		}
		j := strings.Index(line[i:], "]")
		if j < 0 {
			break
		}
		tok := strings.TrimSpace(line[i+1 : i+j])
		if strings.HasPrefix(tok, "h_") {
			out = append(out, tok)
		}
		line = line[i+j+1:]
	}
	return out
}

// Fingerprint hashes a descriptor set, for the provenance block in results
// (SPIKE-01 §7.4). A post-hoc edit to a descriptor changes this.
func Fingerprint(ds []descriptor.Descriptor) string {
	ids := make([]string, 0, len(ds))
	byID := map[string]descriptor.Descriptor{}
	for _, d := range ds {
		ids = append(ids, d.ID)
		byID[d.ID] = d
	}
	sort.Strings(ids)

	h := sha256.New()
	for _, id := range ids {
		d := byID[id]
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%v|%v\n",
			d.ID, d.Action, d.Object, d.Summary, d.Description,
			d.Effects.Requires, d.Effects.Produces)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
