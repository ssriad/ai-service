package shared

import "github.com/airuntime/platform/internal/domain/model"

// DroppedParam records a generation parameter an adapter could not map to a
// deployment and therefore dropped ([15 §3.4], [14 I16]: "dropped with a
// warning, never silently approximated"). It is returned as DATA so the adapter
// emits the warning through the platform's existing observability seam
// (obs.Facilities) — this package invents no warning or logging API.
type DroppedParam struct {
	// Name is the canonical parameter name that was dropped.
	Name string
	// Reason is a short, stable, content-free explanation (e.g. "unsupported").
	Reason string
}

// SupportedParams declares which canonical generation parameters a deployment
// can honor. An adapter constructs one from its static capability knowledge and
// passes it to DropUnsupportedParams. Unset (false) means the parameter is not
// supported and will be dropped rather than approximated.
type SupportedParams struct {
	Temperature     bool
	TopP            bool
	MaxOutputTokens bool
	StopSequences   bool
	ReasoningEffort bool
	Seed            bool
}

// DropUnsupportedParams returns a copy of params with every unsupported field
// cleared, plus the list of what was dropped ([15 §3.4], [14 I16]). It NEVER
// approximates an unsupported parameter onto a different one — the input is
// copied and unsupported fields are zeroed, not remapped. The caller logs the
// returned DroppedParam list via obs.Facilities; this helper does no I/O.
//
// The returned slice is deterministic: parameters are checked in a fixed field
// order, so identical input always yields an identical dropped list (supporting
// [15 I12] determinism).
func DropUnsupportedParams(params model.GenerationParams, supported SupportedParams) (model.GenerationParams, []DroppedParam) {
	var dropped []DroppedParam

	if params.Temperature != nil && !supported.Temperature {
		params.Temperature = nil
		dropped = append(dropped, DroppedParam{Name: "temperature", Reason: "unsupported"})
	}
	if params.TopP != nil && !supported.TopP {
		params.TopP = nil
		dropped = append(dropped, DroppedParam{Name: "top_p", Reason: "unsupported"})
	}
	if params.MaxOutputTokens != nil && !supported.MaxOutputTokens {
		params.MaxOutputTokens = nil
		dropped = append(dropped, DroppedParam{Name: "max_output_tokens", Reason: "unsupported"})
	}
	if len(params.StopSequences) > 0 && !supported.StopSequences {
		params.StopSequences = nil
		dropped = append(dropped, DroppedParam{Name: "stop_sequences", Reason: "unsupported"})
	}
	if params.ReasoningEffort != model.ReasoningDefault && !supported.ReasoningEffort {
		params.ReasoningEffort = model.ReasoningDefault
		dropped = append(dropped, DroppedParam{Name: "reasoning_effort", Reason: "unsupported"})
	}
	if params.Seed != nil && !supported.Seed {
		params.Seed = nil
		dropped = append(dropped, DroppedParam{Name: "seed", Reason: "unsupported"})
	}

	return params, dropped
}
