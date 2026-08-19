// Package liveprovider runs the shared conformance suite against REAL provider
// endpoints ([15 §3.13], [14 §3.15, I15]).
//
// [15 §3.13] is explicit about why this exists:
//
//	"Live-provider runs are required before an adapter is declared
//	 production-ready — recorded fixtures verify mapping logic, but only a live
//	 run verifies that the declarations match reality."
//
// The distinction is the whole point. Fixture runs prove the adapter maps
// correctly what we BELIEVE a provider sends. A live run is the only thing that
// can falsify that belief — that a declared capability actually works, that the
// error taxonomy matches the codes really returned, that the wire model name is
// real. Those are claims about the world, and no fixture can check them.
//
// This package adds NO new assertions. It runs conformance.Run unmodified,
// because [14 I15] admits no provider exemption: one suite, identically applied.
// If a live run needed different assertions, the suite would be describing our
// fixtures rather than the contract.
package liveprovider_test

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
	anthropichttp "github.com/airuntime/platform/internal/adapter/llm/anthropic/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/openai"
	openaihttp "github.com/airuntime/platform/internal/adapter/llm/openai/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Target names a provider a live run can be pointed at.
type Target string

const (
	TargetOpenAI    Target = "openai_compatible"
	TargetAnthropic Target = "anthropic_compatible"
)

// Settings is one live target's DEPLOYMENT configuration ([15 §3.11]): endpoint,
// credential, and the provider's own wire model name. All of it comes from the
// environment, never from tenant configuration ([ADR-0000 P19]).
//
// The wire model name lives here and nowhere above the adapter boundary: it is a
// provider-specific string, and routing never sees it ([14 §3.2 locked]).
type Settings struct {
	Target     Target
	BaseURL    string
	APIKey     string
	WireModel  string
	Deployment model.DeploymentID
	// APIVersion is the Anthropic version header; unused for OpenAI.
	APIVersion string
	// Timeout bounds a single live request.
	Timeout time.Duration
}

// Configured reports whether enough is set to attempt a live run. A target is
// either fully configured or absent — a half-configured target is treated as
// absent rather than being attempted and failing on a missing field, so an
// operator cannot mistake a configuration error for a conformance failure.
func (s Settings) Configured() bool {
	return s.BaseURL != "" && s.APIKey != "" && s.WireModel != ""
}

// Redacted returns the settings safe to print: the credential is replaced, never
// truncated-but-shown. A partially-revealed key is still a leaked key, and test
// output is routinely pasted into issues ([18], [ADR-0010]).
func (s Settings) Redacted() string {
	var b strings.Builder
	b.WriteString(string(s.Target))
	b.WriteString(" base_url=")
	b.WriteString(s.BaseURL)
	b.WriteString(" wire_model=")
	b.WriteString(s.WireModel)
	b.WriteString(" api_key=[redacted]")
	return b.String()
}

// SettingsFor reads a target's settings from the environment.
//
// Variables are namespaced with LIVE_ so a live conformance run can NEVER pick
// up the credentials the running service itself uses. That separation is
// deliberate: a live run sends real requests and spends real money, so it must
// be an explicit act, not something that happens because a deployment happened
// to have provider credentials in its environment.
func SettingsFor(target Target) Settings {
	switch target {
	case TargetOpenAI:
		return Settings{
			Target:     target,
			BaseURL:    os.Getenv("LIVE_OPENAI_BASE_URL"),
			APIKey:     os.Getenv("LIVE_OPENAI_API_KEY"),
			WireModel:  os.Getenv("LIVE_OPENAI_WIRE_MODEL"),
			Deployment: model.DeploymentID(envOr("LIVE_OPENAI_DEPLOYMENT", "live_openai")),
			Timeout:    timeoutOr("LIVE_PROVIDER_TIMEOUT", 60*time.Second),
		}
	case TargetAnthropic:
		return Settings{
			Target:     target,
			BaseURL:    os.Getenv("LIVE_ANTHROPIC_BASE_URL"),
			APIKey:     os.Getenv("LIVE_ANTHROPIC_API_KEY"),
			WireModel:  os.Getenv("LIVE_ANTHROPIC_WIRE_MODEL"),
			Deployment: model.DeploymentID(envOr("LIVE_ANTHROPIC_DEPLOYMENT", "live_anthropic")),
			APIVersion: envOr("LIVE_ANTHROPIC_VERSION", "2023-06-01"),
			Timeout:    timeoutOr("LIVE_PROVIDER_TIMEOUT", 60*time.Second),
		}
	default:
		return Settings{Target: target}
	}
}

// Capabilities are the capabilities a live target is declared to support.
//
// They are DECLARED here and VERIFIED by the suite's capability-honesty
// category, which is the point of a live run: declaring a capability the live
// model does not actually have is exactly the "declared-but-absent" conformance
// failure [15 §3.13] exists to catch. Overridable per deployment because two
// deployments of the same provider genuinely differ.
func (s Settings) Capabilities() model.CapabilitySet {
	if raw := os.Getenv(capabilityEnv(s.Target)); raw != "" {
		return parseCapabilities(raw)
	}
	switch s.Target {
	case TargetOpenAI:
		return shared.DeclareCapabilities(
			model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput)
	case TargetAnthropic:
		return shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling)
	default:
		return model.CapabilitySet{}
	}
}

func capabilityEnv(t Target) string {
	if t == TargetAnthropic {
		return "LIVE_ANTHROPIC_CAPABILITIES"
	}
	return "LIVE_OPENAI_CAPABILITIES"
}

// parseCapabilities maps a comma-separated list onto the closed capability set.
// An unrecognized name is DROPPED rather than guessed: declaring a capability
// the platform does not model would make the honesty check meaningless.
func parseCapabilities(raw string) model.CapabilitySet {
	var caps []model.Capability
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if c, ok := knownCapability(name); ok {
			caps = append(caps, c)
		}
	}
	return shared.DeclareCapabilities(caps...)
}

func knownCapability(n string) (model.Capability, bool) {
	switch model.Capability(n) {
	case model.CapStreaming:
		return model.CapStreaming, true
	case model.CapVision:
		return model.CapVision, true
	case model.CapToolCalling:
		return model.CapToolCalling, true
	case model.CapParallelToolCalls:
		return model.CapParallelToolCalls, true
	case model.CapStructuredOutput:
		return model.CapStructuredOutput, true
	case model.CapJSONMode:
		return model.CapJSONMode, true
	case model.CapReasoningEffort:
		return model.CapReasoningEffort, true
	case model.CapPromptCaching:
		return model.CapPromptCaching, true
	default:
		return "", false
	}
}

// BuildAdapter constructs the real adapter over the real HTTP/SSE transport for
// a live target. It is the SAME construction path the composition root uses —
// a live run that built the adapter differently would be verifying a stack that
// never ships.
func BuildAdapter(s Settings, mintID func() string) (ports.LLMPort, error) {
	if !s.Configured() {
		return nil, perr.New(perr.FailedPrecondition, "LIVE_TARGET_NOT_CONFIGURED",
			perr.I("target", string(s.Target)))
	}
	switch s.Target {
	case TargetOpenAI:
		tx, err := openaihttp.New(openaihttp.Config{
			BaseURL:        s.BaseURL,
			APIKey:         s.APIKey,
			RequestTimeout: s.Timeout,
		})
		if err != nil {
			return nil, err
		}
		return openai.New(openai.Config{
			WireModel:    s.WireModel,
			Deployment:   s.Deployment,
			Capabilities: s.Capabilities(),
		}, tx, mintID)
	case TargetAnthropic:
		tx, err := anthropichttp.New(anthropichttp.Config{
			BaseURL:        s.BaseURL,
			APIKey:         s.APIKey,
			Version:        s.APIVersion,
			RequestTimeout: s.Timeout,
		})
		if err != nil {
			return nil, err
		}
		return anthropic.New(anthropic.Config{
			WireModel:    s.WireModel,
			Deployment:   s.Deployment,
			Capabilities: s.Capabilities(),
			// Anthropic REQUIRES max_tokens on every request, so a live run must
			// supply a deployment default or every call would be rejected.
			DefaultMaxTokens: maxTokensOr("LIVE_ANTHROPIC_MAX_TOKENS", 256),
		}, tx, mintID)
	default:
		return nil, perr.New(perr.Invalid, "LIVE_UNKNOWN_TARGET", perr.I("target", string(s.Target)))
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func maxTokensOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func timeoutOr(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
