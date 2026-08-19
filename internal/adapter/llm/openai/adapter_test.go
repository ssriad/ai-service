package openai

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func ec() *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c"})
	return e
}

func userReq(text string) model.CompleteRequest {
	return model.CompleteRequest{
		Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart(text)}}},
	}
}

// --- Construction ---

func TestNew_ValidatesConfig(t *testing.T) {
	tx := &fixtureTransport{}
	mint := deterministicMint()
	cases := []struct {
		name string
		cfg  Config
		tx   Transport
		mint func() string
		code string
	}{
		{"no wire model", Config{Deployment: "d"}, tx, mint, "OPENAI_WIRE_MODEL_REQUIRED"},
		{"no deployment", Config{WireModel: "m"}, tx, mint, "OPENAI_DEPLOYMENT_REQUIRED"},
		{"no transport", Config{WireModel: "m", Deployment: "d"}, nil, mint, "OPENAI_TRANSPORT_REQUIRED"},
		{"no mint", Config{WireModel: "m", Deployment: "d"}, tx, nil, "OPENAI_MINT_REQUIRED"},
	}
	for _, c := range cases {
		_, err := New(c.cfg, c.tx, c.mint)
		if err == nil || perr.AsError(err).Code() != c.code {
			t.Fatalf("%s: got %v, want %s", c.name, err, c.code)
		}
	}
}

func TestRetryDisabled(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	if !a.RetryDisabled() {
		t.Fatal("adapter must report SDK retry disabled ([15 I7])")
	}
}

// --- Request compilation ---

func TestCompile_SystemBecomesSystemMessage(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hi")
	req.System = []model.ContentPart{model.TextPart("be terse")}
	wire, _ := a.compileComplete(req, false)
	if len(wire.Messages) != 2 || wire.Messages[0].Role != "system" || wire.Messages[0].Content != "be terse" {
		t.Fatalf("system not compiled to leading system message: %+v", wire.Messages)
	}
	if wire.Messages[1].Role != "user" {
		t.Fatalf("user message misplaced: %+v", wire.Messages)
	}
}

func TestCompile_DropsUnsupportedParams(t *testing.T) {
	// This adapter's SupportedParams excludes ReasoningEffort and Seed.
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hi")
	seed := int64(9)
	req.Common.Params = model.GenerationParams{ReasoningEffort: model.ReasoningHigh, Seed: &seed}
	wire, dropped := a.compileComplete(req, false)
	if wire.Seed != nil {
		t.Fatal("unsupported seed not dropped")
	}
	if len(dropped) != 2 {
		t.Fatalf("expected 2 dropped params, got %+v", dropped)
	}
}

func TestCompile_ToolsAndPassthrough(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hi")
	req.Tools = []model.ToolDefinition{{Name: "search", Parameters: []byte(`{"type":"object"}`)}}
	req.Common.Passthrough = &model.Passthrough{Params: []byte(`{"x":1}`)}
	wire, _ := a.compileComplete(req, false)
	if len(wire.Tools) != 1 || wire.Tools[0].Name != "search" {
		t.Fatalf("tool not compiled: %+v", wire.Tools)
	}
	if string(wire.Passthrough) != `{"x":1}` {
		t.Fatalf("passthrough not forwarded verbatim: %q", wire.Passthrough)
	}
}

// --- Response normalization ---

func TestComplete_NormalizesResponse(t *testing.T) {
	tx := &fixtureTransport{response: Response{
		Choices:   []Choice{{Content: "answer", FinishReason: "stop"}},
		Usage:     Usage{PromptTokens: intPtr(7), CompletionTokens: intPtr(3)},
		ModelUsed: "wire-model-x",
	}}
	a := newFixtureAdapter(tx)
	resp, err := a.Complete(context.Background(), ec(), userReq("q"))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Content) != 1 || resp.Content[0].Text != "answer" {
		t.Fatalf("content = %+v", resp.Content)
	}
	if resp.Finish != model.FinishStop {
		t.Fatalf("finish = %q", resp.Finish)
	}
	if resp.Usage.InputTokens != 7 || resp.Usage.Source != model.UsageMeasured {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if resp.Resolution.Deployment != "dep_openai_1" || resp.Resolution.Provider != "openai_compatible" {
		t.Fatalf("resolution = %+v", resp.Resolution)
	}
}

func TestComplete_ToolCallUsesCorrelator(t *testing.T) {
	tx := &fixtureTransport{response: Response{
		Choices: []Choice{{
			ToolCalls:    []ToolCall{{ID: "prov_xyz", Name: "search", Arguments: `{"q":"x"}`}},
			FinishReason: "tool_calls",
		}},
	}}
	a := newFixtureAdapter(tx)
	resp, err := a.Complete(context.Background(), ec(), userReq("q"))
	if err != nil {
		t.Fatal(err)
	}
	var tc *model.ToolCall
	for i := range resp.Content {
		if resp.Content[i].Kind == model.PartToolCall {
			tc = resp.Content[i].ToolCall
		}
	}
	if tc == nil {
		t.Fatal("no tool call surfaced")
	}
	if tc.ID == "prov_xyz" {
		t.Fatal("provider tool-call ID leaked ([15 I13])")
	}
	if !strings.HasPrefix(tc.ID, "tc_") {
		t.Fatalf("tool-call ID not platform-minted: %q", tc.ID)
	}
}

// --- Every finish reason ---

func TestMapFinish_AllTokens(t *testing.T) {
	cases := map[string]model.FinishReason{
		"stop":           model.FinishStop,
		"length":         model.FinishLength,
		"tool_calls":     model.FinishToolCalls,
		"function_call":  model.FinishToolCalls,
		"content_filter": model.FinishContentFilter,
		"unknown_token":  model.FinishError, // coerced by shared normalization
		"":               model.FinishError,
	}
	for token, want := range cases {
		if got := mapFinish(token); got != want {
			t.Fatalf("mapFinish(%q) = %q, want %q", token, got, want)
		}
	}
}

// --- Every canonical error class ---

func TestClassifyCode_EveryClass(t *testing.T) {
	// Each canonical class must be reachable from at least one provider code.
	reached := map[model.ProviderErrorClass]bool{}
	a := newFixtureAdapter(&fixtureTransport{})
	for _, sig := range a.ProviderErrorSignals() {
		pe := a.ClassifyError(sig)
		reached[pe.Class] = true
		if pe.Original == nil {
			t.Fatalf("signal %q produced no preserved original ([15 I5])", sig)
		}
	}
	want := []model.ProviderErrorClass{
		model.ErrRateLimited, model.ErrProviderError, model.ErrOverloaded,
		model.ErrInvalidRequest, model.ErrContextLengthExceeded,
		model.ErrAuthenticationFailed, model.ErrAuthorizationFailed,
		model.ErrContentPolicy, model.ErrModelUnavailable, model.ErrTransient,
	}
	for _, c := range want {
		if !reached[c] {
			t.Fatalf("no provider code maps to class %q", c)
		}
	}
}

func TestClassifyCode_UnknownIsConservative(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	pe := a.ClassifyError("totally_unknown_code")
	if pe.Retryable() || pe.FallbackEligible() {
		t.Fatalf("unknown code not conservative: %+v", pe)
	}
}

// --- Streaming normalization ---

func drainAll(t *testing.T, r model.StreamReader) []model.StreamChunk {
	t.Helper()
	var out []model.StreamChunk
	for {
		c, ok, err := r.Recv()
		if err != nil {
			t.Fatalf("stream recv: %v", err)
		}
		if !ok {
			return out
		}
		out = append(out, c)
	}
}

func TestStream_NormalizesContentAndTerminates(t *testing.T) {
	tx := &fixtureTransport{streamEvents: []StreamEvent{
		{ContentDelta: "a"}, {ContentDelta: "b"}, {FinishReason: "stop"},
	}}
	a := newFixtureAdapter(tx)
	r, err := a.CompleteStream(context.Background(), ec(), userReq("q"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	chunks := drainAll(t, r)
	if len(chunks) != 3 {
		t.Fatalf("expected 3 chunks, got %d", len(chunks))
	}
	if chunks[2].Kind != model.ChunkFinish {
		t.Fatalf("last chunk not finish: %v", chunks[2].Kind)
	}
}

func TestStream_BuffersToolCallUntilComplete(t *testing.T) {
	tx := &fixtureTransport{streamEvents: []StreamEvent{
		{ToolCallDelta: &ToolCallDelta{ProviderID: "p1", Name: "f"}},
		{ToolCallDelta: &ToolCallDelta{ProviderID: "p1", ArgsFragment: `{"a":`}},
		{ToolCallDelta: &ToolCallDelta{ProviderID: "p1", ArgsFragment: `1}`}},
		{FinishReason: "tool_calls"},
	}}
	a := newFixtureAdapter(tx)
	r, _ := a.CompleteStream(context.Background(), ec(), userReq("q"))
	defer r.Close()
	chunks := drainAll(t, r)

	// Exactly one start and one complete; no partial-args chunk surfaced.
	var starts, completes int
	var completeArgs string
	for _, c := range chunks {
		switch c.Kind {
		case model.ChunkToolCallStart:
			starts++
		case model.ChunkToolCallComplete:
			completes++
			completeArgs = string(c.ToolCall.Arguments)
		case model.ChunkToolCallDelta:
			if c.ToolCall != nil && len(c.ToolCall.Arguments) > 0 {
				t.Fatal("partial tool-call args surfaced ([15 I14])")
			}
		}
	}
	if starts != 1 || completes != 1 {
		t.Fatalf("starts=%d completes=%d, want 1/1", starts, completes)
	}
	if completeArgs != `{"a":1}` {
		t.Fatalf("assembled args = %q", completeArgs)
	}
}

func TestStream_MidStreamErrorTerminates(t *testing.T) {
	tx := &fixtureTransport{}
	a := newFixtureAdapter(tx)
	// A receiver that yields one content event then a provider error.
	recv := &fixtureReceiver{
		events: []StreamEvent{{ContentDelta: "x"}},
		midErr: &ProviderError{Code: "500", Raw: []byte("boom")},
	}
	r := newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(a.mint), "dep_openai_1")
	chunks := drainAll(t, r)
	last := chunks[len(chunks)-1]
	if last.Kind != model.ChunkError || last.Err == nil {
		t.Fatalf("mid-stream error not terminal: %+v", last)
	}
	if last.Err.Class != model.ErrProviderError {
		t.Fatalf("error class = %q", last.Err.Class)
	}
}

func TestStream_SilentClosureSynthesizesTerminal(t *testing.T) {
	// A stream that ends WITHOUT a finish frame must not close silently ([15 I15]).
	tx := &fixtureTransport{streamEvents: []StreamEvent{{ContentDelta: "x"}}}
	a := newFixtureAdapter(tx)
	r, _ := a.CompleteStream(context.Background(), ec(), userReq("q"))
	defer r.Close()
	chunks := drainAll(t, r)
	last := chunks[len(chunks)-1]
	if last.Kind != model.ChunkError {
		t.Fatalf("silent closure not caught; last = %v", last.Kind)
	}
}

func TestStream_ClosePropagates(t *testing.T) {
	recv := &fixtureReceiver{events: []StreamEvent{{FinishReason: "stop"}}}
	r := newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(deterministicMint()), "d")
	_ = r.Close()
	if !recv.closed {
		t.Fatal("Close did not propagate to the receiver ([15 I9])")
	}
}

// --- Structured output ---

func TestGenerateStructured_ReportsMechanism(t *testing.T) {
	tx := &fixtureTransport{response: Response{Choices: []Choice{{Content: `{"ok":true}`, FinishReason: "stop"}}}}
	a := newFixtureAdapter(tx) // declares CapStructuredOutput => native
	resp, err := a.GenerateStructured(context.Background(), ec(), model.GenerateStructuredRequest{
		Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("q")}}},
		Output:   model.OutputContract{Schema: []byte(`{"type":"object"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Mechanism != model.StructuredNative {
		t.Fatalf("mechanism = %q, want native", resp.Mechanism)
	}
	if resp.Resolution.CapabilityEmulated {
		t.Fatal("native mechanism should not be flagged emulated")
	}
	if string(resp.Structured) != `{"ok":true}` {
		t.Fatalf("structured = %q", resp.Structured)
	}
}

func TestGenerateStructured_DegradedMechanismFlagged(t *testing.T) {
	// A deployment declaring only json_mode downgrades and flags emulation.
	a, _ := New(Config{
		WireModel: "m", Deployment: "d",
		Capabilities:    shared.DeclareCapabilities(model.CapJSONMode),
		SupportedParams: shared.SupportedParams{},
	}, &fixtureTransport{response: Response{Choices: []Choice{{Content: "{}", FinishReason: "stop"}}}}, deterministicMint())
	resp, _ := a.GenerateStructured(context.Background(), ec(), model.GenerateStructuredRequest{
		Output: model.OutputContract{Schema: []byte(`{}`)},
	})
	if resp.Mechanism != model.StructuredJSONMode || !resp.Resolution.CapabilityEmulated {
		t.Fatalf("json-mode downgrade not flagged: %+v", resp)
	}
}

// --- Embeddings ---

func TestEmbed_NormalizesVectors(t *testing.T) {
	tx := &fixtureTransport{embed: EmbedResponse{
		Vectors: [][]float32{{0.1, 0.2}, {0.3, 0.4}}, Usage: Usage{PromptTokens: intPtr(4)}, ModelUsed: "wire-model-x",
	}}
	a := newFixtureAdapter(tx)
	resp, err := a.Embed(context.Background(), ec(), model.EmbedRequest{
		Inputs: [][]model.ContentPart{{model.TextPart("a")}, {model.TextPart("b")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Vectors) != 2 || resp.Vectors[1][1] != 0.4 {
		t.Fatalf("vectors = %+v", resp.Vectors)
	}
	if len(tx.lastEmbed.Inputs) != 2 || tx.lastEmbed.Inputs[0] != "a" {
		t.Fatalf("embed inputs not compiled: %+v", tx.lastEmbed.Inputs)
	}
}

// --- Passthrough preservation ---

func TestEchoPassthrough_Verbatim(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	original := []byte(`{"provider":"x","n":1}`)
	got := a.EchoPassthrough(&model.Passthrough{Params: original})
	if string(got) != string(original) {
		t.Fatalf("passthrough altered: %q", got)
	}
	if a.EchoPassthrough(nil) != nil {
		t.Fatal("nil passthrough should echo nil")
	}
}

// --- Health & capabilities ---

func TestHealthAndCapabilities(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	h, err := a.Health(context.Background(), ec(), "dep_openai_1")
	if err != nil || !h.Routable() {
		t.Fatalf("health = %+v, err=%v", h, err)
	}
	caps, err := a.Capabilities(context.Background(), ec(), "dep_openai_1")
	if err != nil || !caps.Has(model.CapToolCalling) {
		t.Fatalf("caps = %+v, err=%v", caps, err)
	}
}

func TestUnsupportedOperationsAreTyped(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	if _, err := a.GenerateImage(context.Background(), ec(), model.GenerateImageRequest{}); perr.AsError(err).Class() != perr.Unimplemented {
		t.Fatal("GenerateImage should be Unimplemented")
	}
	if _, err := a.Transcribe(context.Background(), ec(), model.TranscribeRequest{}); perr.AsError(err).Class() != perr.Unimplemented {
		t.Fatal("Transcribe should be Unimplemented")
	}
}

// --- Malformed provider payloads ---

func TestComplete_MalformedNoChoice(t *testing.T) {
	tx := &fixtureTransport{response: Response{Choices: nil}} // malformed
	a := newFixtureAdapter(tx)
	_, err := a.Complete(context.Background(), ec(), userReq("q"))
	if err == nil {
		t.Fatal("expected error for no-choice response")
	}
	var pe model.ProviderError
	if !asProviderError(err, &pe) {
		t.Fatalf("error is not a ProviderError: %v", err)
	}
}

func TestComplete_TransportErrorMapped(t *testing.T) {
	tx := &fixtureTransport{doErr: &ProviderError{Code: "429", Raw: []byte("rate limited")}}
	a := newFixtureAdapter(tx)
	_, err := a.Complete(context.Background(), ec(), userReq("q"))
	var pe model.ProviderError
	if !asProviderError(err, &pe) || pe.Class != model.ErrRateLimited {
		t.Fatalf("transport error not mapped to rate_limited: %v", err)
	}
	if string(pe.Original) != "rate limited" {
		t.Fatalf("original not preserved: %q", pe.Original)
	}
}

func TestComplete_NonProviderTransportErrorMapped(t *testing.T) {
	tx := &fixtureTransport{doErr: context.DeadlineExceeded} // not a *ProviderError
	a := newFixtureAdapter(tx)
	_, err := a.Complete(context.Background(), ec(), userReq("q"))
	var pe model.ProviderError
	if !asProviderError(err, &pe) {
		t.Fatalf("non-provider error not normalized: %v", err)
	}
}

// --- Deterministic compilation ---

func TestCompileRequest_Deterministic(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hello")
	req.Tools = []model.ToolDefinition{{Name: "search", Parameters: []byte(`{"type":"object"}`)}}
	temp := 0.7
	req.Common.Params = model.GenerationParams{Temperature: &temp}
	first := a.CompileRequest(req)
	for i := 0; i < 100; i++ {
		if string(a.CompileRequest(req)) != string(first) {
			t.Fatal("nondeterministic request compilation ([15 I12])")
		}
	}
}

// --- Race safety: the adapter is immutable and safe for concurrent calls;
// per-request state (assembler/correlator) is created per call. ---

func TestAdapter_ConcurrentCalls(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each goroutine gets its own fixture transport (the fixture records
			// lastReq, so sharing it would race the FIXTURE, not the adapter). The
			// adapter itself holds no mutable state; per-request state is per call.
			tx := &fixtureTransport{
				response:     Response{Choices: []Choice{{Content: "ok", FinishReason: "stop"}}, Usage: Usage{PromptTokens: intPtr(1)}},
				streamEvents: []StreamEvent{{ContentDelta: "a"}, {FinishReason: "stop"}},
			}
			a := newFixtureAdapter(tx)
			for i := 0; i < 200; i++ {
				if _, err := a.Complete(context.Background(), ec(), userReq("q")); err != nil {
					t.Errorf("complete: %v", err)
					return
				}
				r, err := a.CompleteStream(context.Background(), ec(), userReq("q"))
				if err != nil {
					t.Errorf("stream: %v", err)
					return
				}
				for {
					_, ok, e := r.Recv()
					if e != nil {
						t.Errorf("recv: %v", e)
						break
					}
					if !ok {
						break
					}
				}
				_ = r.Close()
			}
		}()
	}
	wg.Wait()
}

// asProviderError unwraps a returned error into a model.ProviderError value.
func asProviderError(err error, out *model.ProviderError) bool {
	pe, ok := err.(model.ProviderError)
	if ok {
		*out = pe
	}
	return ok
}
