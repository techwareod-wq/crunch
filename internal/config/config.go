package config

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"github.com/atharva-ng/crunch/internal/util/log"
)

// maxSQSBatchSize is the hard ceiling AWS imposes on ReceiveMessage's
// MaxNumberOfMessages. Values above this are rejected per-call, which stalls
// the consumer, so the batch size is clamped here rather than trusted blindly.
const maxSQSBatchSize = 10

const (
	// defaultEnvironment is the only baked-in default left: it is needed before
	// the values file is loaded (it selects which values/<env>/values.yaml to
	// read). It must name an environment that has a values file, since an
	// unmatched environment is now fatal (see LoadValues). All other operational
	// defaults now live in values.yaml.
	defaultEnvironment = "integration"

	envProduction  = "production"
	envDevelopment = "development"
)

type DatabaseConfig struct {
	URL  string
	Name string
}

type ServerConfig struct {
	Port string
	// AllowedOrigins is the CORS allowlist. Empty means permissive ("*"),
	// preserving the prior default for local/dev.
	AllowedOrigins []string
	// AllowedHosts is the Host-header allowlist. Empty means no restriction;
	// when set, requests whose Host is not listed are rejected (see
	// middleware.HostGuard). Production lists the public API host.
	AllowedHosts []string
	// HTTP server timeouts (see LoadHTTPTimeouts). A route that may
	// legitimately run longer extends its own write deadline
	// (middleware.ExtendWriteDeadline).
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
}

// Default HTTP server timeouts.
const (
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultReadTimeout       = 30 * time.Second
	DefaultWriteTimeout      = 60 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
)

type ClerkConfig struct {
	SecretKey     string
	WebhookSecret string
	// AdminServiceToken / AdminServiceEmail: the frontend's hardcoded admin
	// login (see middleware.SetAdminServiceLogin). Both empty = off.
	AdminServiceToken string
	AdminServiceEmail string
}

type EnvConfig struct {
	Environment string
}

type AWSConfig struct {
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	// PublicBucket holds public media (listing photos, public docs). It is
	// readable only through CloudFront (OAC bucket policy) — never via ACLs
	// (D-015).
	PublicBucket string
	// PrivateBucket holds staff-only docs; served by short-lived presigned
	// GETs only. No public access.
	PrivateBucket string
	// PublicMediaBaseURL is the CloudFront origin in front of PublicBucket,
	// e.g. "https://media.example.com". Public media URLs = base + "/" + key.
	PublicMediaBaseURL string
}

// MapsConfig holds the Google Maps Platform key (geocoding, D-061/D-078).
// Empty disables geocoding: drafts save without a pin and editors set it by
// hand.
type MapsConfig struct {
	GoogleAPIKey string
}

type LLMConfig struct {
	AnthropicAPIKey string
	// VoyageAPIKey enables embeddings (AI search similar matches, D-082).
	VoyageAPIKey string
	// AISearchProvider picks AI search's extraction LLM: "anthropic"
	// (default) or "groq".
	AISearchProvider string
	// GroqAPIKey / GroqModel configure the Groq provider. GroqMode is how
	// it makes the forced extraction call: "json" (default) or "tool".
	GroqAPIKey string
	GroqModel  string
	GroqMode   string
}

type SQSConfig struct {
	QueueURL            string
	DLQUrl              string
	WaitTimeSeconds     int
	VisibilityTimeout   int
	MaxMessagesPerBatch int
}

type AsyncHandlerConfig struct {
	WorkerCount     int
	MaxRetries      int
	ShutdownTimeout time.Duration
}

// RateLimitConfig is the per-IP limit on the anonymous /v1/public search and
// listing routes (internal/ratelimit). The finder keeps its own FINDER_*
// budget but shares ProxySecret.
type RateLimitConfig struct {
	// ProxySecret is shared with the frontend's server-side proxy, which
	// sends it (X-WH-Proxy-Secret) with the visitor's IP (X-WH-Client-IP).
	// Empty trusts no forwarded client IP: behind the proxy every visitor
	// then shares one bucket.
	ProxySecret string
	// TrustProxyHeaders takes the client IP from CF-Connecting-IP /
	// X-Forwarded-For for direct callers. Only behind a proxy that sets them.
	TrustProxyHeaders bool
	// PublicPerMin / PublicBurst: one budget across the public routes.
	PublicPerMin int
	PublicBurst  int
}

// Defaults for the public route limit: generous enough for fast browsing
// (an Explore session fires a search + map call per filter change), low
// enough that one IP can't walk the catalog.
const (
	DefaultPublicRatePerMin = 120
	DefaultPublicRateBurst  = 60
	// minProxySecretLen is the length under which a set secret is warned about.
	minProxySecretLen = 32
)

type AppConfig struct {
	Database     DatabaseConfig
	Server       ServerConfig
	Env          EnvConfig
	Clerk        ClerkConfig
	AWS          AWSConfig
	LLM          LLMConfig
	Maps         MapsConfig
	SQS          SQSConfig
	AsyncHandler AsyncHandlerConfig
	RateLimit    RateLimitConfig
	// Values holds the YAML-sourced runtime tunables + external API URLs. The
	// loaders below read it as their default layer (env vars still override).
	Values Values
}

func (c *AppConfig) LoadDatabaseConfig() {
	c.Database.URL = os.Getenv("MONGO_URI")
	c.Database.Name = os.Getenv("MONGO_DB_NAME")
	if c.Database.Name == "" {
		c.Database.Name = c.Values.Server.DefaultDBName
	}
}

func (c *AppConfig) LoadServerConfig() {
	c.Server.Port = os.Getenv("PORT")
	if c.Server.Port == "" {
		c.Server.Port = c.Values.Server.Port
	}
	c.Server.AllowedOrigins = parseCSV(os.Getenv("CORS_ALLOWED_ORIGINS"))
	// Host allowlist: env override (ALLOWED_HOSTS, CSV) falls back to the
	// per-environment values.yaml. Empty leaves the server unrestricted.
	c.Server.AllowedHosts = c.Values.Server.AllowedHosts
	if envHosts := parseCSV(os.Getenv("ALLOWED_HOSTS")); len(envHosts) > 0 {
		c.Server.AllowedHosts = envHosts
	}
	c.LoadHTTPTimeouts()
}

// LoadRateLimitConfig reads PROXY_SHARED_SECRET, TRUST_PROXY_HEADERS,
// PUBLIC_RATE_PER_MIN and PUBLIC_RATE_BURST (unset or invalid → default).
func (c *AppConfig) LoadRateLimitConfig() {
	c.RateLimit.ProxySecret = strings.TrimSpace(os.Getenv("PROXY_SHARED_SECRET"))
	c.RateLimit.TrustProxyHeaders, _ = strconv.ParseBool(strings.TrimSpace(os.Getenv("TRUST_PROXY_HEADERS")))
	c.RateLimit.PublicPerMin = DefaultPublicRatePerMin
	if n := atoiEnv("PUBLIC_RATE_PER_MIN"); n > 0 {
		c.RateLimit.PublicPerMin = n
	}
	c.RateLimit.PublicBurst = DefaultPublicRateBurst
	if n := atoiEnv("PUBLIC_RATE_BURST"); n > 0 {
		c.RateLimit.PublicBurst = n
	}
	switch {
	case c.RateLimit.ProxySecret == "" && c.Env.IsProd():
		log.Warn("PROXY_SHARED_SECRET is not set: visitors behind the frontend proxy share one rate-limit bucket")
	case c.RateLimit.ProxySecret != "" && len(c.RateLimit.ProxySecret) < minProxySecretLen:
		log.Warn("PROXY_SHARED_SECRET is short; use at least 32 random characters", "length", len(c.RateLimit.ProxySecret))
	}
}

// LoadHTTPTimeouts sets the http.Server timeouts from HTTP_READ_HEADER_TIMEOUT,
// HTTP_READ_TIMEOUT, HTTP_WRITE_TIMEOUT and HTTP_IDLE_TIMEOUT (a Go duration
// such as "45s" or "2m", or whole seconds such as "45"), each falling back to
// its default when unset or invalid.
func (c *AppConfig) LoadHTTPTimeouts() {
	c.Server.ReadHeaderTimeout = durationEnv("HTTP_READ_HEADER_TIMEOUT", os.Getenv("HTTP_READ_HEADER_TIMEOUT"), DefaultReadHeaderTimeout)
	c.Server.ReadTimeout = durationEnv("HTTP_READ_TIMEOUT", os.Getenv("HTTP_READ_TIMEOUT"), DefaultReadTimeout)
	c.Server.WriteTimeout = durationEnv("HTTP_WRITE_TIMEOUT", os.Getenv("HTTP_WRITE_TIMEOUT"), DefaultWriteTimeout)
	c.Server.IdleTimeout = durationEnv("HTTP_IDLE_TIMEOUT", os.Getenv("HTTP_IDLE_TIMEOUT"), DefaultIdleTimeout)
}

// durationEnv parses raw (the value of env var name) as a positive Go
// duration or whole seconds; empty or invalid returns def (invalid is logged).
func durationEnv(name, raw string, def time.Duration) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	if _, err := strconv.Atoi(raw); err == nil {
		raw += "s"
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		log.Warn("invalid duration env override, using default", "var", name, "value", raw, "default", def.String())
		return def
	}
	return d
}

// LoadSiteConfig lets the deploy set the public site / admin panel origins
// (PUBLIC_BASE_URL, ADMIN_BASE_URL) over the values.yaml defaults. They feed
// listing links in the enquiry inbox and the listing JSON-LD url.
func (c *AppConfig) LoadSiteConfig() {
	if v := strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")); v != "" {
		c.Values.WarehouseHub.PublicBaseURL = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("ADMIN_BASE_URL")); v != "" {
		c.Values.WarehouseHub.AdminBaseURL = strings.TrimRight(v, "/")
	}
}

// atoiEnv reads an integer env override. An unset (empty) var returns 0 so the
// caller falls back to its YAML default. A set-but-malformed value is logged
// and also treated as 0 (fall back to the default) rather than silently
// swallowed, so a typo like ASYNC_WORKER_COUNT=ten surfaces in the logs.
func atoiEnv(name string) int {
	raw := os.Getenv(name)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		log.Warn("malformed integer env override, using default", "var", name, "value", raw)
		return 0
	}
	return n
}

// parseCSV splits a comma-separated env value into trimmed, non-empty entries.
func parseCSV(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (c *AppConfig) LoadEnvConfig() {
	c.Env.Environment = os.Getenv("ENVIRONMENT")
	if c.Env.Environment == "" {
		c.Env.Environment = defaultEnvironment
	}
}

func (c *AppConfig) LoadClerkConfig() {
	c.Clerk.SecretKey = os.Getenv("CLERK_SECRET_KEY")
	c.Clerk.WebhookSecret = os.Getenv("CLERK_WEBHOOK_SECRET")
	c.Clerk.AdminServiceToken = os.Getenv("ADMIN_SERVICE_TOKEN")
	c.Clerk.AdminServiceEmail = os.Getenv("ADMIN_SERVICE_EMAIL")
}

func (c *AppConfig) LoadAWSConfig() {
	c.AWS.Region = os.Getenv("AWS_REGION")
	if c.AWS.Region == "" {
		c.AWS.Region = c.Values.Server.AWSRegion
	}
	c.AWS.AccessKeyID = os.Getenv("AWS_ACCESS_KEY_ID")
	c.AWS.SecretAccessKey = os.Getenv("AWS_SECRET_ACCESS_KEY")
	c.AWS.PublicBucket = os.Getenv("AWS_S3_PUBLIC_BUCKET")
	c.AWS.PrivateBucket = os.Getenv("AWS_S3_PRIVATE_BUCKET")
	c.AWS.PublicMediaBaseURL = strings.TrimRight(os.Getenv("PUBLIC_MEDIA_BASE_URL"), "/")
}

func (c *EnvConfig) IsProd() bool {
	return c.Environment == envProduction
}

func (c *EnvConfig) IsDev() bool {
	return c.Environment == envDevelopment
}

func (c *AppConfig) LoadLLMConfig() {
	c.LLM.AnthropicAPIKey = os.Getenv("ANTHROPIC_API_KEY")
	c.LLM.VoyageAPIKey = os.Getenv("VOYAGE_API_KEY")

	c.LLM.AISearchProvider = strings.ToLower(strings.TrimSpace(os.Getenv("AISEARCH_PROVIDER")))
	if c.LLM.AISearchProvider == "" {
		c.LLM.AISearchProvider = "anthropic"
	}
	c.LLM.GroqAPIKey = os.Getenv("GROQ_API_KEY")
	c.LLM.GroqModel = strings.TrimSpace(os.Getenv("AISEARCH_GROQ_MODEL"))
	c.LLM.GroqMode = "json"
	if strings.EqualFold(strings.TrimSpace(os.Getenv("AISEARCH_GROQ_MODE")), "tool") {
		c.LLM.GroqMode = "tool"
	}

	// AISEARCH_TIMEOUT_MS overrides warehousehub.aisearch.llmDeadlineMillis.
	if raw := strings.TrimSpace(os.Getenv("AISEARCH_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			c.Values.WarehouseHub.AISearch.LLMDeadlineMillis = ms
		} else {
			log.Warn("AISEARCH_TIMEOUT_MS is not a positive integer, ignored", "value", raw)
		}
	}
}

func (c *AppConfig) LoadMapsConfig() {
	c.Maps.GoogleAPIKey = os.Getenv("GOOGLE_MAPS_API_KEY")
}

func (c *AppConfig) LoadSQSConfig() {
	c.SQS.QueueURL = os.Getenv("SQS_QUEUE_URL")
	c.SQS.DLQUrl = os.Getenv("SQS_DLQ_URL")

	waitTime := atoiEnv("SQS_WAIT_TIME_SECONDS")
	if waitTime == 0 {
		waitTime = c.Values.SQS.WaitTimeSeconds
	}
	c.SQS.WaitTimeSeconds = waitTime

	visTimeout := atoiEnv("SQS_VISIBILITY_TIMEOUT")
	if visTimeout == 0 {
		visTimeout = c.Values.SQS.VisibilityTimeout
	}
	c.SQS.VisibilityTimeout = visTimeout

	// Batch size has no env var — it is a pure YAML tunable.
	batch := c.Values.SQS.MaxMessagesPerBatch
	if batch > maxSQSBatchSize {
		log.Warn("sqs.maxMessagesPerBatch exceeds AWS limit, clamping",
			"configured", batch,
			"clampedTo", maxSQSBatchSize,
		)
		batch = maxSQSBatchSize
	}
	c.SQS.MaxMessagesPerBatch = batch
}

func (c *AppConfig) LoadAsyncHandlerConfig() {
	workerCount := atoiEnv("ASYNC_WORKER_COUNT")
	if workerCount == 0 {
		workerCount = c.Values.Async.WorkerCount
	}
	c.AsyncHandler.WorkerCount = workerCount

	maxRetries := atoiEnv("ASYNC_MAX_RETRIES")
	if maxRetries == 0 {
		maxRetries = c.Values.Async.MaxRetries
	}
	c.AsyncHandler.MaxRetries = maxRetries

	shutdownSec := atoiEnv("ASYNC_SHUTDOWN_TIMEOUT_SECONDS")
	if shutdownSec == 0 {
		shutdownSec = c.Values.Async.ShutdownSeconds
	}
	c.AsyncHandler.ShutdownTimeout = time.Duration(shutdownSec) * time.Second
}

func LoadConfigFromEnv(c *AppConfig) error {
	_ = godotenv.Load()
	// Environment must be resolved first: it selects which values/<env>/values.yaml
	// LoadValues reads. Every loader below then consumes c.Values as its default.
	c.LoadEnvConfig()
	if err := LoadValues(c); err != nil {
		return err
	}
	c.LoadDatabaseConfig()
	c.LoadServerConfig()
	c.LoadRateLimitConfig()
	c.LoadSiteConfig()
	c.LoadClerkConfig()
	c.LoadAWSConfig()
	c.LoadLLMConfig()
	c.LoadMapsConfig()
	c.LoadSQSConfig()
	c.LoadAsyncHandlerConfig()
	return nil
}
