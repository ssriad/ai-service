// Deployment configuration: parsing, total validation, and fail-fast startup
// ([01 §3.12.5] "Deployment configuration comes from environment and ConfigMaps,
// is validated at startup, and fails fast" — [22 §2] is the doc this references
// and it does not exist in this repository; this file implements the requirement
// from the numbered doc directly, per the established ruling that a numbered doc
// is authoritative even when an ADR/doc it cites is missing).
//
// The design point: EVERY env var is parsed and validated in ONE pass, and every
// error is collected before anything fails. An operator who has typo'd three
// variables sees all three failures on one boot, not one per restart — the
// difference between "fails fast" meaning fast to detect and fast per mistake.
package main

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// deploymentConfig is every value this binary reads from the environment,
// parsed and validated ONCE. Nothing below main() reads os.Getenv directly — a
// value either arrived through this struct or it is not deployment
// configuration. This is what makes "validated at startup" true rather than
// aspirational: a typo in a variable nothing constructs until the first request
// touches it (e.g. a lazily-built adapter) would otherwise surface as a runtime
// error long after boot, not a startup failure.
type deploymentConfig struct {
	listenAddr string

	store       string // "postgres" | "memory"
	databaseURL string

	// relayDatabaseURL, when set, authenticates as airuntime_relay
	// (BYPASSRLS) — the SAME env var and role cmd/relay itself requires.
	// Its one consumer here is the timer poller ([07 §3.12] "Durable
	// timer... fires at least once"): finding every tenant's fired timers
	// in one poll needs a cross-tenant read, which the ordinary
	// airuntime_app pool (databaseURL) cannot honestly provide. Empty
	// means the poller does not start — "absence, not a disabled flag,"
	// the same discipline natsURL below already follows; a deployment
	// with no durable-timer workflows simply omits it.
	relayDatabaseURL string

	redisURL string

	// natsURL is JetStream's connection string — the bus M4's plugin host
	// PublishEvent host service dispatches through ([05 §3.5.1]). Empty
	// means unconfigured, the SAME "absence, not a disabled flag" pattern
	// redisURL uses: the plugin host is simply not constructed for this
	// deployment rather than silently no-op'ing PublishEvent calls it
	// cannot actually deliver.
	natsURL string

	otel otelConfig

	openai    providerConfig // zero value = unconfigured (openai.baseURL == "")
	anthropic providerConfig

	modelCatalogPath string // "" = embedded

	gatewayCache        gatewayCacheConfig // enabled == false = disabled
	resilience          resilienceConfig
	idempotencyDeadline time.Duration

	configCacheMaxEntries int
	configCacheMaxBytes   int
	devConfigRoot         string

	// pluginSourceRoot, when set, points the M4 Lifecycle Manager's
	// LocalSource at a directory of dev-only plugin artifacts
	// ([05 §3.12.1]'s "LocalSource — filesystem — dev"). Empty means no
	// admission pass runs at startup — the plugin host itself may still be
	// configured (NATS_URL) with an empty catalogue, exactly like a real
	// deployment before its first plugin is installed.
	pluginSourceRoot string
	// hostABI is this build's own ABI version ([ADR-0000 V2]) — a platform
	// build fact, not an operator-tunable value, but exposed as a var
	// (not a const) so a test can override it without a full rebuild.
	hostABI int

	// pluginTLS, when every field is set, makes LocalSource dial plugin
	// instances over real mTLS (internal/adapter/pluginhost.Dialer)
	// instead of the default insecure dev dial ([05 §3.5]'s "mTLS with
	// plugin identity"). Any field left empty means insecure dialing —
	// the SAME "absence, not a disabled flag" pattern every other optional
	// adapter in this file uses; there is no partial-mTLS mode.
	pluginTLS pluginTLSConfig

	// drainTimeout bounds graceful shutdown ([01 §3.11] "preStop: drain
	// streams"): how long the server waits for in-flight work to finish after
	// SIGTERM before forcing a stop.
	drainTimeout time.Duration

	// auth is the claim JWT verification policy ([ADR-0045], [20 §10]
	// positions 5+6). Zero value (signingMethod == "") means unconfigured —
	// the SAME "absence, not a disabled flag" pattern pluginTLS uses: claims
	// are still parsed from the wire's JWT, just not cryptographically
	// verified, rather than this deployment silently accepting a stronger
	// guarantee than it actually provides.
	auth authConfig
}

// authConfig is the deployment's raw JWT verification settings, before
// grpcapi.NewAuthConfig resolves signingMethod/verificationKey into a real
// jwt.SigningMethod and parsed key. Kept as plain strings here (not
// grpcapi.AuthConfig) so cmd/airuntime's config package never imports the
// adapter layer for a type it only carries, matching providerConfig's own
// separation from the adapter it configures.
type authConfig struct {
	signingMethod   string // "" = unconfigured
	verificationKey string // raw HMAC secret, or PEM-encoded public key
	issuer          string
	audience        string
}

func (c authConfig) configured() bool { return c.signingMethod != "" }

type otelConfig struct {
	enabled            bool
	serviceName        string
	serviceVersion     string
	environment        string
	otlpTraceEndpoint  string
	otlpMetricEndpoint string
	insecure           bool
	sampleRatio        float64
	logLevel           string
}

// providerConfig is one LLM provider's deployment binding. baseURL == "" means
// the provider is not configured — the SAME "absence, not a disabled flag"
// pattern used throughout the gateway ([14 §3.11]/[15 §3.11] deployment-scoped
// credentials).
type providerConfig struct {
	baseURL    string
	apiKey     string
	wireModel  string
	deployment string
	// org is OpenAI-specific (empty for Anthropic); version is Anthropic-specific
	// (empty for OpenAI). Carried here rather than split into two types because
	// the validation and env-parsing shape is otherwise identical, and splitting
	// would duplicate every other field for one differing one.
	org     string
	version string
}

// pluginTLSConfig is the three cert-file paths internal/adapter/pluginhost.
// Dialer needs. All three must be set together or the plugin host falls
// back to insecure dialing — see the deploymentConfig field's own doc
// comment for why there is no partial-mTLS mode.
type pluginTLSConfig struct {
	caFile   string
	certFile string
	keyFile  string
}

func (c pluginTLSConfig) configured() bool {
	return c.caFile != "" && c.certFile != "" && c.keyFile != ""
}

type gatewayCacheConfig struct {
	enabled       bool
	maxEntries    int
	ttl           time.Duration
	maxEntryBytes int
}

type resilienceConfig struct {
	breakerEnabled          bool
	breakerFailureThreshold int
	breakerOpenDuration     time.Duration
	breakerHalfOpenProbes   int

	bulkheadEnabled        bool
	bulkheadMaxConcurrent  int
	bulkheadMaxQueueDepth  int
	bulkheadAcquireTimeout time.Duration
}

// configError is one field's validation failure, collected rather than raised
// immediately — the mechanism behind the "every error on one boot" property.
type configError struct {
	field  string
	detail string
}

func (e configError) Error() string { return fmt.Sprintf("%s: %s", e.field, e.detail) }

// configLoader accumulates errors across many independent reads instead of
// stopping at the first. Each helper returns a zero value on failure and
// records the error, so the CALLER never has to branch on ok — the loader's
// errs slice is the single place failure is checked, once, at the end.
type configLoader struct {
	errs []error
}

func (l *configLoader) fail(field, detail string) {
	l.errs = append(l.errs, configError{field: field, detail: detail})
}

// str reads a string var, applying def when unset. No validation possible for a
// bare string — always succeeds.
func (l *configLoader) str(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// requiredStr reads a string var that MUST be non-empty when required is true.
// Used for the credential/endpoint pair that makes a provider "configured": if
// exactly one of the pair is set, that is very likely a typo'd or half-pasted
// configuration, not "unconfigured" — and failing fast here is what catches it
// before the adapter is silently absent.
// boolCount reports how many of the given conditions are true — used to
// detect a PARTIALLY-set group of related fields (some true, some false)
// as distinct from either all-set or all-absent.
func boolCount(conds ...bool) int {
	n := 0
	for _, c := range conds {
		if c {
			n++
		}
	}
	return n
}

func (l *configLoader) requiredIfEither(field, a, aVal, b, bVal string) {
	if (aVal == "") != (bVal == "") {
		l.fail(field, fmt.Sprintf("%s and %s must both be set or both be empty (got %s=%q %s=%q)",
			a, b, a, redactIfSecret(a, aVal), b, redactIfSecret(b, bVal)))
	}
}

// redactIfSecret keeps a credential out of a validation error's text ([18]
// "never expose ... secrets"). Only the presence/absence of a KEY-shaped
// variable needs reporting, never its value.
func redactIfSecret(key, val string) string {
	if val == "" {
		return ""
	}
	if isSecretKey(key) {
		return "<redacted>"
	}
	return val
}

func isSecretKey(key string) bool {
	return len(key) >= 7 && (key[len(key)-7:] == "API_KEY")
}

// int reads a positive integer var with a default, failing when the value is
// present but not a valid positive integer.
func (l *configLoader) int(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		l.fail(key, fmt.Sprintf("not a valid integer: %q", v))
		return def
	}
	return n
}

// positiveInt is int, additionally rejecting ≤0 — for bounds a zero or negative
// value would silently disable or misconfigure (e.g. a queue depth of 0 changes
// admission semantics rather than being invalid on its face, so callers that
// want "0 means off" use int directly; this is for values with no such
// interpretation).
func (l *configLoader) positiveInt(key string, def int) int {
	n := l.int(key, def)
	if n <= 0 {
		l.fail(key, fmt.Sprintf("must be > 0, got %d", n))
	}
	return n
}

// duration reads a time.Duration var, failing on an unparsable value.
func (l *configLoader) duration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.fail(key, fmt.Sprintf("not a valid duration: %q", v))
		return def
	}
	return d
}

// float reads a float64 var, failing on an unparsable value.
func (l *configLoader) float(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		l.fail(key, fmt.Sprintf("not a valid number: %q", v))
		return def
	}
	return f
}

// boolVar reads a boolean var by exact string match against "true", so an
// operator's typo (e.g. "True", "1") is a silent false rather than a loud
// failure. Matching the existing envOr-based `== "true"` convention exactly
// (increment 15 and earlier) rather than introducing strconv.ParseBool's wider
// and DIFFERENT acceptance set (which would change behavior for values already
// in use, e.g. "1").
func boolVar(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	return v == "true"
}

// ratio validates a float lies in [0,1] — the shape every sample ratio in this
// config needs.
func (l *configLoader) ratio(key string, def float64) float64 {
	f := l.float(key, def)
	if f < 0 || f > 1 {
		l.fail(key, fmt.Sprintf("must be within [0,1], got %v", f))
	}
	return f
}

// loadConfig parses and validates every deployment-scoped environment variable
// in one pass, returning the complete config and every validation error found —
// never just the first. main() is the only caller; it is the one place a
// failure ends the process ([01 §3.12.5] fail fast).
func loadConfig() (deploymentConfig, []error) {
	l := &configLoader{}
	var cfg deploymentConfig

	cfg.listenAddr = l.str("LISTEN_ADDR", ":8080")

	cfg.store = l.str("STORE", "memory")
	if cfg.store != "memory" && cfg.store != "postgres" {
		l.fail("STORE", fmt.Sprintf(`must be "memory" or "postgres", got %q`, cfg.store))
	}
	cfg.databaseURL = os.Getenv("DATABASE_URL")
	if cfg.store == "postgres" && cfg.databaseURL == "" {
		l.fail("DATABASE_URL", `required when STORE=postgres`)
	}

	cfg.redisURL = os.Getenv("REDIS_URL")
	cfg.natsURL = os.Getenv("NATS_URL")
	cfg.relayDatabaseURL = os.Getenv("RELAY_DATABASE_URL")

	cfg.otel = otelConfig{
		enabled:            boolVar("OTEL_ENABLED", false),
		serviceName:        l.str("OTEL_SERVICE_NAME", "airuntime"),
		serviceVersion:     l.str("OTEL_SERVICE_VERSION", "dev"),
		environment:        l.str("OTEL_ENVIRONMENT", "development"),
		otlpTraceEndpoint:  os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"),
		otlpMetricEndpoint: os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"),
		insecure:           boolVar("OTEL_EXPORTER_OTLP_INSECURE", true),
		sampleRatio:        l.ratio("OTEL_TRACES_SAMPLER_RATIO", 1.0),
		logLevel:           l.str("LOG_LEVEL", "info"),
	}

	cfg.openai = providerConfig{
		baseURL:    os.Getenv("OPENAI_BASE_URL"),
		apiKey:     os.Getenv("OPENAI_API_KEY"),
		wireModel:  l.str("OPENAI_WIRE_MODEL", "gpt-4o-mini"),
		deployment: l.str("OPENAI_DEPLOYMENT", "openai_default"),
		org:        os.Getenv("OPENAI_ORG"),
	}
	l.requiredIfEither("OPENAI_BASE_URL/OPENAI_API_KEY", "OPENAI_BASE_URL", cfg.openai.baseURL, "OPENAI_API_KEY", cfg.openai.apiKey)

	cfg.anthropic = providerConfig{
		baseURL:    os.Getenv("ANTHROPIC_BASE_URL"),
		apiKey:     os.Getenv("ANTHROPIC_API_KEY"),
		wireModel:  l.str("ANTHROPIC_WIRE_MODEL", "claude-sonnet-4-5"),
		deployment: l.str("ANTHROPIC_DEPLOYMENT", "anthropic_default"),
		version:    os.Getenv("ANTHROPIC_VERSION"),
	}
	l.requiredIfEither("ANTHROPIC_BASE_URL/ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", cfg.anthropic.baseURL, "ANTHROPIC_API_KEY", cfg.anthropic.apiKey)

	cfg.modelCatalogPath = os.Getenv("MODEL_CATALOG_PATH")

	if size := os.Getenv("GATEWAY_CACHE_MAX_ENTRIES"); size != "" {
		cfg.gatewayCache.enabled = true
		cfg.gatewayCache.maxEntries = l.positiveInt("GATEWAY_CACHE_MAX_ENTRIES", 0)
		cfg.gatewayCache.ttl = l.duration("GATEWAY_CACHE_TTL", 5*time.Minute)
		cfg.gatewayCache.maxEntryBytes = l.positiveInt("GATEWAY_CACHE_MAX_ENTRY_BYTES", 262144)
	}

	cfg.resilience = resilienceConfig{
		breakerEnabled:          boolVar("GATEWAY_BREAKER_ENABLED", true),
		breakerFailureThreshold: l.positiveInt("GATEWAY_BREAKER_FAILURE_THRESHOLD", 5),
		breakerOpenDuration:     l.duration("GATEWAY_BREAKER_OPEN_DURATION", 30*time.Second),
		breakerHalfOpenProbes:   l.positiveInt("GATEWAY_BREAKER_HALF_OPEN_PROBES", 1),

		bulkheadEnabled:        boolVar("GATEWAY_BULKHEAD_ENABLED", true),
		bulkheadMaxConcurrent:  l.positiveInt("GATEWAY_BULKHEAD_MAX_CONCURRENT", 64),
		bulkheadMaxQueueDepth:  l.int("GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH", 128),
		bulkheadAcquireTimeout: l.duration("GATEWAY_BULKHEAD_ACQUIRE_TIMEOUT", 5*time.Second),
	}
	if cfg.resilience.bulkheadMaxQueueDepth < 0 {
		l.fail("GATEWAY_BULKHEAD_MAX_QUEUE_DEPTH", fmt.Sprintf("must be >= 0, got %d", cfg.resilience.bulkheadMaxQueueDepth))
	}

	cfg.idempotencyDeadline = l.duration("GRPC_DEADLINE_CAP", 30*time.Second)

	cfg.configCacheMaxEntries = l.positiveInt("CONFIG_CACHE_MAX_ENTRIES", 4096)
	cfg.configCacheMaxBytes = l.positiveInt("CONFIG_CACHE_MAX_BYTES", 16*1024*1024)
	cfg.devConfigRoot = l.str("DEV_CONFIG_ROOT", "dev/config")

	cfg.pluginSourceRoot = os.Getenv("PLUGIN_SOURCE_ROOT")
	cfg.hostABI = l.positiveInt("PLUGIN_HOST_ABI", 1)

	cfg.pluginTLS = pluginTLSConfig{
		caFile: os.Getenv("PLUGIN_TLS_CA_FILE"), certFile: os.Getenv("PLUGIN_TLS_CERT_FILE"), keyFile: os.Getenv("PLUGIN_TLS_KEY_FILE"),
	}
	if set := boolCount(cfg.pluginTLS.caFile != "", cfg.pluginTLS.certFile != "", cfg.pluginTLS.keyFile != ""); set != 0 && set != 3 {
		l.fail("PLUGIN_TLS_CA_FILE/PLUGIN_TLS_CERT_FILE/PLUGIN_TLS_KEY_FILE",
			"must all be set together or all be empty — a partial mTLS configuration would silently fall back to insecure dialing")
	}

	cfg.drainTimeout = l.duration("DRAIN_TIMEOUT", 20*time.Second)

	cfg.auth = authConfig{
		signingMethod:   os.Getenv("AUTH_JWT_SIGNING_METHOD"),
		verificationKey: os.Getenv("AUTH_JWT_VERIFICATION_KEY"),
		issuer:          os.Getenv("AUTH_JWT_ISSUER"),
		audience:        os.Getenv("AUTH_JWT_AUDIENCE"),
	}
	if set := boolCount(cfg.auth.signingMethod != "", cfg.auth.verificationKey != "", cfg.auth.issuer != "", cfg.auth.audience != ""); set != 0 && set != 4 {
		l.fail("AUTH_JWT_SIGNING_METHOD/AUTH_JWT_VERIFICATION_KEY/AUTH_JWT_ISSUER/AUTH_JWT_AUDIENCE",
			"must all be set together or all be empty — a partial JWT verification configuration would silently fall back to unverified claims")
	}

	return cfg, l.errs
}
