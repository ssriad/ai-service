package anthropic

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
		{"no model", Config{Deployment: "d", DefaultMaxTokens: 1}, tx, mint, "ANTHROPIC_WIRE_MODEL_REQUIRED"},
		{"no deployment", Config{WireModel: "m", DefaultMaxTokens: 1}, tx, mint, "ANTHROPIC_DEPLOYMENT_REQUIRED"},
		{"no transport", Config{WireModel: "m", Deployment: "d", DefaultMaxTokens: 1}, nil, mint, "ANTHROPIC_TRANSPORT_REQUIRED"},
		{"no mint", Config{WireModel: "m", Deployment: "d", DefaultMaxTokens: 1}, tx, nil, "ANTHROPIC_MINT_REQUIRED"},
		{"no max tokens", Config{WireModel: "m", Deployment: "d"}, tx, mint, "ANTHROPIC_DEFAULT_MAX_TOKENS_REQUIRED"},
	}
	for _, c := range cases {
		_, err := New(c.cfg, c.tx, c.mint)
		if err == nil || perr.AsError(err).Code() != c.code {
			t.Fatalf("%s: got %v, want %s", c.name, err, c.code)
		}
	}
}

func TestRetryDisabled(t *testing.T) {
	if !newFixtureAdapter(&fixtureTransport{}).RetryDisabled() {
		t.Fatal("adapter must report SDK retry disabled ([15 I7])")
	}
}

// --- Request compilation: the Anthropic-specific system handling ---

func TestCompile_SystemIsTopLevelNotMessage(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hi")
	req.System = []model.ContentPart{model.TextPart("be terse")}
	wire, _ := a.compileComplete(req, false)

	if wire.System != "be terse" {
		t.Fatalf("system not top-level: %q", wire.System)
	}
	// The user message is the ONLY message — system is NOT a message ([15 §3.11]).
	if len(wire.Messages) != 1 || wire.Messages[0].Role != "user" {
		t.Fatalf("system leaked into messages: %+v", wire.Messages)
	}
}

func TestCompile_MaxTokensDefaultAndOverride(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{}) // DefaultMaxTokens 1024
	wire, _ := a.compileComplete(userReq("hi"), false)
	if wire.MaxTokens != 1024 {
		t.Fatalf("default max tokens = %d, want 1024", wire.MaxTokens)
	}
	req := userReq("hi")
	mx := 50
	req.Common.Params.MaxOutputTokens = &mx
	wire, _ = a.compileComplete(req, false)
	if wire.MaxTokens != 50 {
		t.Fatalf("override max tokens = %d, want 50", wire.MaxTokens)
	}
}

func TestCompile_ToolResultBecomesUserMessage(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := model.CompleteRequest{
		Messages: []model.Message{{
			Role: model.RoleTool,
			Parts: []model.ContentPart{{
				Kind:       model.PartToolResult,
				ToolResult: &model.ToolResult{CallID: "tc_1", Content: []model.ContentPart{model.TextPart("42")}},
			}},
		}},
	}
	wire, _ := a.compileComplete(req, false)
	// Anthropic has no "tool" role: a tool result rides on a user message.
	if wire.Messages[0].Role != "user" {
		t.Fatalf("tool result not on user message: %+v", wire.Messages[0])
	}
	if wire.Messages[0].Blocks[0].Type != BlockToolResult || wire.Messages[0].Blocks[0].ToolResultID != "tc_1" {
		t.Fatalf("tool_result block wrong: %+v", wire.Messages[0].Blocks[0])
	}
}

func TestCompile_DropsUnsupportedParams(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{}) // no Seed / ReasoningEffort support
	req := userReq("hi")
	seed := int64(9)
	req.Common.Params = model.GenerationParams{ReasoningEffort: model.ReasoningHigh, Seed: &seed}
	_, dropped := a.compileComplete(req, false)
	if len(dropped) != 2 {
		t.Fatalf("expected 2 dropped, got %+v", dropped)
	}
}

func TestCompile_Passthrough(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hi")
	req.Common.Passthrough = &model.Passthrough{Params: []byte(`{"x":1}`)}
	wire, _ := a.compileComplete(req, false)
	if string(wire.Passthrough) != `{"x":1}` {
		t.Fatalf("passthrough not forwarded: %q", wire.Passthrough)
	}
}

// --- Response normalization ---

func TestComplete_NormalizesResponse(t *testing.T) {
	tx := &fixtureTransport{response: Response{
		Content:    []ContentBlock{{Type: BlockText, Text: "answer"}},
		StopReason: "end_turn",
		Usage:      Usage{InputTokens: intPtr(7), OutputTokens: intPtr(3), CacheReadTokens: intPtr(2)},
		ModelUsed:  "wire-model-x",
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
	if resp.Usage.InputTokens != 7 || resp.Usage.CachedInputTokens != 2 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if resp.Resolution.Provider != "anthropic_compatible" || resp.Resolution.Deployment != "dep_anthropic_1" {
		t.Fatalf("resolution = %+v", resp.Resolution)
	}
}

func TestComplete_ToolUseUsesCorrelator(t *testing.T) {
	tx := &fixtureTransport{response: Response{
		Content:    []ContentBlock{{Type: BlockToolUse, ToolUseID: "toolu_xyz", ToolUseName: "search", ToolUseInput: []byte(`{"q":"x"}`)}},
		StopReason: "tool_use",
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
	if tc.ID == "toolu_xyz" {
		t.Fatal("provider tool id leaked ([15 I13])")
	}
	if !strings.HasPrefix(tc.ID, "tc_") {
		t.Fatalf("tool id not platform-minted: %q", tc.ID)
	}
}

// --- Every finish reason ---

func TestMapFinish_AllReasons(t *testing.T) {
	cases := map[string]model.FinishReason{
		"end_turn":      model.FinishStop,
		"stop_sequence": model.FinishStop,
		"max_tokens":    model.FinishLength,
		"tool_use":      model.FinishToolCalls,
		"refusal":       model.FinishContentFilter,
		"weird":         model.FinishError,
		"":              model.FinishError,
	}
	for reason, want := range cases {
		if got := mapFinish(reason); got != want {
			t.Fatalf("mapFinish(%q) = %q, want %q", reason, got, want)
		}
	}
}

// --- Every canonical error class ---

func TestClassifyCode_EveryClass(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	reached := map[model.ProviderErrorClass]bool{}
	for _, sig := range a.ProviderErrorSignals() {
		pe := a.ClassifyError(sig)
		reached[pe.Class] = true
		if pe.Original == nil {
			t.Fatalf("signal %q lost original ([15 I5])", sig)
		}
	}
	for _, c := range []model.ProviderErrorClass{
		model.ErrRateLimited, model.ErrOverloaded, model.ErrProviderError,
		model.ErrInvalidRequest, model.ErrContextLengthExceeded, model.ErrAuthenticationFailed,
		model.ErrAuthorizationFailed, model.ErrContentPolicy, model.ErrModelUnavailable, model.ErrTransient,
	} {
		if !reached[c] {
			t.Fatalf("no code maps to class %q", c)
		}
	}
}

func TestClassifyCode_UnknownIsConservative(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	pe := a.ClassifyError("totally_unknown")
	if pe.Retryable() || pe.FallbackEligible() {
		t.Fatalf("unknown not conservative: %+v", pe)
	}
}

// --- Streaming normalization ---

func drainAll(t *testing.T, r model.StreamReader) []model.StreamChunk {
	t.Helper()
	var out []model.StreamChunk
	for {
		c, ok, err := r.Recv()
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		if !ok {
			return out
		}
		out = append(out, c)
	}
}

func TestStream_NormalizesAndTerminates(t *testing.T) {
	tx := &fixtureTransport{streamEvents: []StreamEvent{
		{TextDelta: "a"}, {TextDelta: "b"}, {StopReason: "end_turn"},
	}}
	a := newFixtureAdapter(tx)
	r, _ := a.CompleteStream(context.Background(), ec(), userReq("q"))
	defer r.Close()
	chunks := drainAll(t, r)
	if chunks[len(chunks)-1].Kind != model.ChunkFinish {
		t.Fatalf("last chunk not finish: %v", chunks[len(chunks)-1].Kind)
	}
}

func TestStream_BuffersToolUseUntilComplete(t *testing.T) {
	tx := &fixtureTransport{streamEvents: []StreamEvent{
		{ToolUseStart: &ToolUseStart{ProviderID: "toolu_1", Name: "f", Index: 0}},
		{ToolInputDelta: &ToolInputDelta{Index: 0, PartialJSON: `{"a":`}},
		{ToolInputDelta: &ToolInputDelta{Index: 0, PartialJSON: `1}`}},
		{StopReason: "tool_use"},
	}}
	a := newFixtureAdapter(tx)
	r, _ := a.CompleteStream(context.Background(), ec(), userReq("q"))
	defer r.Close()
	chunks := drainAll(t, r)

	var starts, completes int
	var args string
	for _, c := range chunks {
		switch c.Kind {
		case model.ChunkToolCallStart:
			starts++
		case model.ChunkToolCallComplete:
			completes++
			args = string(c.ToolCall.Arguments)
		case model.ChunkToolCallDelta:
			if c.ToolCall != nil && len(c.ToolCall.Arguments) > 0 {
				t.Fatal("partial tool args surfaced ([15 I14])")
			}
		}
	}
	if starts != 1 || completes != 1 || args != `{"a":1}` {
		t.Fatalf("starts=%d completes=%d args=%q", starts, completes, args)
	}
}

func TestStream_MidStreamErrorTerminates(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	recv := &fixtureReceiver{
		events: []StreamEvent{{TextDelta: "x"}},
		midErr: &ProviderError{Code: "overloaded_error", Raw: []byte("boom")},
	}
	r := newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(a.mint), "dep_anthropic_1")
	chunks := drainAll(t, r)
	last := chunks[len(chunks)-1]
	if last.Kind != model.ChunkError || last.Err == nil || last.Err.Class != model.ErrOverloaded {
		t.Fatalf("mid-stream error not terminal/classified: %+v", last)
	}
}

func TestStream_SilentClosureSynthesizesTerminal(t *testing.T) {
	tx := &fixtureTransport{streamEvents: []StreamEvent{{TextDelta: "x"}}} // no stop
	a := newFixtureAdapter(tx)
	r, _ := a.CompleteStream(context.Background(), ec(), userReq("q"))
	defer r.Close()
	chunks := drainAll(t, r)
	if chunks[len(chunks)-1].Kind != model.ChunkError {
		t.Fatalf("silent closure not caught: %v", chunks[len(chunks)-1].Kind)
	}
}

func TestStream_ClosePropagates(t *testing.T) {
	recv := &fixtureReceiver{events: []StreamEvent{{StopReason: "end_turn"}}}
	r := newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(deterministicMint()), "d")
	_ = r.Close()
	if !recv.closed {
		t.Fatal("Close did not propagate ([15 I9])")
	}
}

// --- Embeddings and media: typed unsupported ---

func TestUnsupportedOperations(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	if _, err := a.Embed(context.Background(), ec(), model.EmbedRequest{}); perr.AsError(err).Class() != perr.Unimplemented {
		t.Fatal("Embed should be Unimplemented (Anthropic has no embeddings)")
	}
	if _, err := a.GenerateImage(context.Background(), ec(), model.GenerateImageRequest{}); perr.AsError(err).Class() != perr.Unimplemented {
		t.Fatal("GenerateImage should be Unimplemented")
	}
	if _, err := a.Transcribe(context.Background(), ec(), model.TranscribeRequest{}); perr.AsError(err).Class() != perr.Unimplemented {
		t.Fatal("Transcribe should be Unimplemented")
	}
}

// --- Passthrough / health / capabilities ---

func TestEchoPassthrough(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	original := []byte(`{"a":1}`)
	if string(a.EchoPassthrough(&model.Passthrough{Params: original})) != string(original) {
		t.Fatal("passthrough altered")
	}
}

func TestHealthAndCapabilities(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	if h, _ := a.Health(context.Background(), ec(), "d"); !h.Routable() {
		t.Fatal("expected routable health")
	}
	if caps, _ := a.Capabilities(context.Background(), ec(), "d"); !caps.Has(model.CapToolCalling) {
		t.Fatal("expected tool calling capability")
	}
}

// --- Malformed provider payloads ---

func TestComplete_MalformedEmpty(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{response: Response{}})
	_, err := a.Complete(context.Background(), ec(), userReq("q"))
	var pe model.ProviderError
	if !asProviderError(err, &pe) {
		t.Fatalf("empty response not mapped to provider error: %v", err)
	}
}

func TestComplete_TransportErrorMapped(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{doErr: &ProviderError{Code: "rate_limit_error", Raw: []byte("limited")}})
	_, err := a.Complete(context.Background(), ec(), userReq("q"))
	var pe model.ProviderError
	if !asProviderError(err, &pe) || pe.Class != model.ErrRateLimited {
		t.Fatalf("not mapped to rate_limited: %v", err)
	}
	if string(pe.Original) != "limited" {
		t.Fatalf("original lost: %q", pe.Original)
	}
}

// --- Deterministic compilation ---

func TestCompileRequest_Deterministic(t *testing.T) {
	a := newFixtureAdapter(&fixtureTransport{})
	req := userReq("hello")
	req.System = []model.ContentPart{model.TextPart("sys")}
	req.Tools = []model.ToolDefinition{{Name: "search", Parameters: []byte(`{"type":"object"}`)}}
	first := a.CompileRequest(req)
	for i := 0; i < 100; i++ {
		if string(a.CompileRequest(req)) != string(first) {
			t.Fatal("nondeterministic compilation ([15 I12])")
		}
	}
}

// --- Race safety ---

func TestAdapter_ConcurrentCalls(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx := &fixtureTransport{
				response:     Response{Content: []ContentBlock{{Type: BlockText, Text: "ok"}}, StopReason: "end_turn", Usage: Usage{InputTokens: intPtr(1)}},
				streamEvents: []StreamEvent{{TextDelta: "a"}, {StopReason: "end_turn"}},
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
					if e != nil || !ok {
						break
					}
				}
				_ = r.Close()
			}
		}()
	}
	wg.Wait()
}

func asProviderError(err error, out *model.ProviderError) bool {
	pe, ok := err.(model.ProviderError)
	if ok {
		*out = pe
	}
	return ok
}
