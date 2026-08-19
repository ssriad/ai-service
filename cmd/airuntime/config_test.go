package main

import (
	"os"
	"testing"
	"time"
)

// withEnv sets the given vars for the duration of the test and restores
// whatever was there before — including unsetting a var that was previously
// absent, so tests never leak into each other via a stale environment.
func withEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	type prior struct {
		val string
		set bool
	}
	saved := make(map[string]prior, len(kv))
	for k := range kv {
		v, ok := os.LookupEnv(k)
		saved[k] = prior{val: v, set: ok}
	}
	for k, v := range kv {
		if err := os.Setenv(k, v); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for k, p := range saved {
			if p.set {
				_ = os.Setenv(k, p.val)
			} else {
				_ = os.Unsetenv(k)
			}
		}
	})
}

// clearAllKnownVars resets every var loadConfig reads, so a test starts from a
// clean slate regardless of what the OS environment happens to hold (e.g. a
// developer's shell with OPENAI_API_KEY exported).
func clearAllKnownVars(t *testing.T) {
	t.Helper()
	keys := []string{
		"LISTEN_ADDR", "STORE", "DATABASE_URL", "REDIS_URL", "NATS_URL",
		"OTEL_ENABLED", "OTEL_SERVICE_NAME", "OTEL_SERVICE_VERSION", "OTEL_ENVIRONMENT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_TRACES_SAMPLER_RATIO", "LOG_LEVEL",
		"OPENAI_BASE_URL", "OPENAI_API_KEY", "OPENAI_WIRE_MODEL", "OPENAI_DEPLOYMENT", "OPENAI_ORG",
		"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_WIRE_MODEL", "ANTHROPIC_DEPLOYMENT", "ANTHROPIC_VERSION",
		"MODEL_CATALOG_PATH",
		"GATEWAY_CACHE_MAX_ENTRIES", "GATEWAY_CACHE_TTL", "GATEWAY_CACHE_MAX_ENTRY_BYTES",
		"GATEWAY_BREAKER_ENABLED", "GATEWAY_BREAKER_FAILURE_THRESHOLD", "GATEWAY_BREAKER_OPEN_DURATION", "GATEWAY_BREAKER_HALF_OPEN_PROBES",
		"GATEWAY_BULKHEAD_ENABLED", "GATEWAY_BULKHEAD_MAX_CONCURRENT", "GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH", "GATEWAY_BULKHEAD_ACQUIRE_TIMEOUT",
		"GRPC_DEADLINE_CAP",
		"CONFIG_CACHE_MAX_ENTRIES", "CONFIG_CACHE_MAX_BYTES", "DEV_CONFIG_ROOT",
		"PLUGIN_SOURCE_ROOT", "PLUGIN_HOST_ABI",
		"PLUGIN_TLS_CA_FILE", "PLUGIN_TLS_CERT_FILE", "PLUGIN_TLS_KEY_FILE",
		"DRAIN_TIMEOUT",
	}
	kv := make(map[string]string, len(keys))
	for _, k := range keys {
		kv[k] = ""
	}
	withEnv(t, kv)
	for _, k := range keys {
		_ = os.Unsetenv(k)
	}
}

// --- Defaults ---

func TestLoadConfig_DefaultsAreValid(t *testing.T) {
	clearAllKnownVars(t)
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("defaults produced errors: %v", errs)
	}
	if cfg.listenAddr != ":8080" {
		t.Errorf("listenAddr = %q, want :8080", cfg.listenAddr)
	}
	if cfg.store != "memory" {
		t.Errorf("store = %q, want memory (the offline-runnable default, [A8])", cfg.store)
	}
	if cfg.openai.baseURL != "" || cfg.anthropic.baseURL != "" {
		t.Error("a provider is configured with no env set — must default to ABSENT, never a guessed endpoint")
	}
	if cfg.gatewayCache.enabled {
		t.Error("cache defaults to enabled — must be OFF by absence ([ADR-0000 P8])")
	}
	if !cfg.resilience.breakerEnabled || !cfg.resilience.bulkheadEnabled {
		t.Error("resilience controls default to disabled — [14 §3.18] wants them on by default")
	}
	if cfg.natsURL != "" {
		t.Error("natsURL defaults to ABSENT by default — the plugin host must not be silently constructed with a guessed broker")
	}
	if cfg.pluginSourceRoot != "" {
		t.Error("pluginSourceRoot defaults to ABSENT — no admission pass should run without an explicit source")
	}
	if cfg.hostABI != 1 {
		t.Errorf("hostABI = %d, want 1 (the default platform build ABI)", cfg.hostABI)
	}
}

func TestLoadConfig_PluginSourceRootAndHostABIParsed(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"PLUGIN_SOURCE_ROOT": "dev/plugins", "PLUGIN_HOST_ABI": "3"})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if cfg.pluginSourceRoot != "dev/plugins" {
		t.Errorf("pluginSourceRoot = %q, want dev/plugins", cfg.pluginSourceRoot)
	}
	if cfg.hostABI != 3 {
		t.Errorf("hostABI = %d, want 3", cfg.hostABI)
	}
}

func TestLoadConfig_PluginTLSFullyConfiguredAccepted(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{
		"PLUGIN_TLS_CA_FILE": "/etc/ca.pem", "PLUGIN_TLS_CERT_FILE": "/etc/cert.pem", "PLUGIN_TLS_KEY_FILE": "/etc/key.pem",
	})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !cfg.pluginTLS.configured() {
		t.Fatal("expected pluginTLS.configured() to be true when all three files are set")
	}
}

func TestLoadConfig_PluginTLSAbsentAccepted(t *testing.T) {
	clearAllKnownVars(t)
	_, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
}

func TestLoadConfig_PluginTLSPartiallyConfiguredRejected(t *testing.T) {
	table := []map[string]string{
		{"PLUGIN_TLS_CA_FILE": "/etc/ca.pem"},
		{"PLUGIN_TLS_CERT_FILE": "/etc/cert.pem"},
		{"PLUGIN_TLS_CA_FILE": "/etc/ca.pem", "PLUGIN_TLS_CERT_FILE": "/etc/cert.pem"},
	}
	for _, env := range table {
		clearAllKnownVars(t)
		withEnv(t, env)
		_, errs := loadConfig()
		if len(errs) == 0 {
			t.Fatalf("expected a partial PLUGIN_TLS_* configuration to be rejected, env=%v", env)
		}
	}
}

func TestLoadConfig_NATSURLParsed(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"NATS_URL": "nats://broker:4222"})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if cfg.natsURL != "nats://broker:4222" {
		t.Errorf("natsURL = %q, want nats://broker:4222", cfg.natsURL)
	}
}

// --- The core new property: ALL errors reported together, not first-fail ---

func TestLoadConfig_CollectsEveryError(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{
		"STORE":                     "postgres", // DATABASE_URL missing → error 1
		"OPENAI_BASE_URL":           "http://x", // OPENAI_API_KEY missing → error 2
		"GATEWAY_CACHE_MAX_ENTRIES": "-5",       // invalid → error 3
		"OTEL_TRACES_SAMPLER_RATIO": "3.0",      // out of [0,1] → error 4
	})
	_, errs := loadConfig()
	if len(errs) != 4 {
		t.Fatalf("got %d error(s), want exactly 4 — a first-fail implementation would stop early: %v", len(errs), errs)
	}
}

// --- Individual validations ---

func TestLoadConfig_PostgresRequiresDatabaseURL(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"STORE": "postgres"})
	_, errs := loadConfig()
	if !containsField(errs, "DATABASE_URL") {
		t.Fatalf("expected a DATABASE_URL error, got: %v", errs)
	}
}

func TestLoadConfig_UnknownStoreRejected(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"STORE": "sqlite"})
	_, errs := loadConfig()
	if !containsField(errs, "STORE") {
		t.Fatalf("expected a STORE error for an unknown value, got: %v", errs)
	}
}

func TestLoadConfig_HalfConfiguredProviderRejected(t *testing.T) {
	table := []struct {
		name string
		env  map[string]string
	}{
		{"openai_key_without_url", map[string]string{"OPENAI_API_KEY": "sk-x"}},
		{"openai_url_without_key", map[string]string{"OPENAI_BASE_URL": "http://x"}},
		{"anthropic_key_without_url", map[string]string{"ANTHROPIC_API_KEY": "sk-x"}},
		{"anthropic_url_without_key", map[string]string{"ANTHROPIC_BASE_URL": "http://x"}},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			clearAllKnownVars(t)
			withEnv(t, tc.env)
			_, errs := loadConfig()
			if len(errs) == 0 {
				t.Fatal("a half-configured provider (one of URL/key set, not both) was silently accepted")
			}
		})
	}
}

func TestLoadConfig_FullyConfiguredProviderAccepted(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"OPENAI_BASE_URL": "http://x", "OPENAI_API_KEY": "sk-x"})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("a fully-configured provider was rejected: %v", errs)
	}
	if cfg.openai.baseURL != "http://x" || cfg.openai.apiKey != "sk-x" {
		t.Fatal("provider config not populated from env")
	}
}

func TestLoadConfig_InvalidIntegerRejected(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"CONFIG_CACHE_MAX_ENTRIES": "not-a-number"})
	_, errs := loadConfig()
	if !containsField(errs, "CONFIG_CACHE_MAX_ENTRIES") {
		t.Fatalf("expected a CONFIG_CACHE_MAX_ENTRIES error, got: %v", errs)
	}
}

func TestLoadConfig_InvalidDurationRejected(t *testing.T) {
	clearAllKnownVars(t)
	// GATEWAY_CACHE_TTL is only parsed once the cache is enabled — enabling it
	// via MAX_ENTRIES is what makes the TTL field reachable at all.
	withEnv(t, map[string]string{
		"GATEWAY_CACHE_MAX_ENTRIES": "100",
		"GATEWAY_CACHE_TTL":         "five minutes",
	})
	_, errs := loadConfig()
	if !containsField(errs, "GATEWAY_CACHE_TTL") {
		t.Fatalf("expected a GATEWAY_CACHE_TTL error, got: %v", errs)
	}
}

func TestLoadConfig_NonPositiveBoundsRejected(t *testing.T) {
	table := []string{
		"GATEWAY_BREAKER_FAILURE_THRESHOLD",
		"GATEWAY_BREAKER_HALF_OPEN_PROBES",
		"GATEWAY_BULKHEAD_MAX_CONCURRENT",
		"CONFIG_CACHE_MAX_ENTRIES",
		"CONFIG_CACHE_MAX_BYTES",
	}
	for _, key := range table {
		t.Run(key, func(t *testing.T) {
			clearAllKnownVars(t)
			withEnv(t, map[string]string{key: "0"})
			_, errs := loadConfig()
			if !containsField(errs, key) {
				t.Fatalf("expected a %s error for a zero value, got: %v", key, errs)
			}
		})
	}
}

func TestLoadConfig_NegativeQueueDepthRejectedButZeroAllowed(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{"GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH": "-1"})
	_, errs := loadConfig()
	if !containsField(errs, "GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH") {
		t.Fatalf("expected a queue-depth error for -1, got: %v", errs)
	}

	clearAllKnownVars(t)
	withEnv(t, map[string]string{"GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH": "0"})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("a zero queue depth (no queueing, not invalid) was rejected: %v", errs)
	}
	if cfg.resilience.bulkheadMaxQueueDepth != 0 {
		t.Fatal("queue depth not parsed")
	}
}

func TestLoadConfig_SampleRatioMustBeAFraction(t *testing.T) {
	for _, bad := range []string{"-0.1", "1.5"} {
		t.Run(bad, func(t *testing.T) {
			clearAllKnownVars(t)
			withEnv(t, map[string]string{"OTEL_TRACES_SAMPLER_RATIO": bad})
			_, errs := loadConfig()
			if !containsField(errs, "OTEL_TRACES_SAMPLER_RATIO") {
				t.Fatalf("expected an OTEL_TRACES_SAMPLER_RATIO error for %q, got: %v", bad, errs)
			}
		})
	}
}

// --- Secrets never appear in error text ([18] "never expose secrets") ---

func TestLoadConfig_ValidationErrorsNeverContainSecretValues(t *testing.T) {
	clearAllKnownVars(t)
	const secret = "sk-super-secret-token-xyz"
	withEnv(t, map[string]string{"OPENAI_API_KEY": secret})
	_, errs := loadConfig()
	for _, e := range errs {
		if containsSubstring(e.Error(), secret) {
			t.Fatalf("a validation error leaked the API key: %v", e)
		}
	}
}

// --- Parsed values reach the struct correctly ---

func TestLoadConfig_DurationsAndBoundsParsed(t *testing.T) {
	clearAllKnownVars(t)
	withEnv(t, map[string]string{
		"GATEWAY_BREAKER_OPEN_DURATION":     "45s",
		"GATEWAY_BULKHEAD_ACQUIRE_TIMEOUT":  "2500ms",
		"DRAIN_TIMEOUT":                     "1m",
		"GATEWAY_BREAKER_FAILURE_THRESHOLD": "9",
	})
	cfg, errs := loadConfig()
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if cfg.resilience.breakerOpenDuration != 45*time.Second {
		t.Errorf("breakerOpenDuration = %v, want 45s", cfg.resilience.breakerOpenDuration)
	}
	if cfg.resilience.bulkheadAcquireTimeout != 2500*time.Millisecond {
		t.Errorf("bulkheadAcquireTimeout = %v, want 2500ms", cfg.resilience.bulkheadAcquireTimeout)
	}
	if cfg.drainTimeout != time.Minute {
		t.Errorf("drainTimeout = %v, want 1m", cfg.drainTimeout)
	}
	if cfg.resilience.breakerFailureThreshold != 9 {
		t.Errorf("breakerFailureThreshold = %d, want 9", cfg.resilience.breakerFailureThreshold)
	}
}

func containsField(errs []error, field string) bool {
	for _, e := range errs {
		ce, ok := e.(configError)
		if ok && ce.field == field {
			return true
		}
	}
	return false
}

func containsSubstring(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
