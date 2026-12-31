// Package config loads runtime configuration from the environment (12-factor).
// All defaults live here, in one place.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Env         string
	HTTPPort    string
	DatabaseURL string
	// Database pool sizing (API process only; the migrate command and
	// pg_dump backups use their own connections and are unaffected,
	// including by DBStatementTimeout).
	DBMaxConns         int
	DBMinConns         int
	DBMaxConnLifetime  time.Duration
	DBMaxConnIdleTime  time.Duration
	DBStatementTimeout time.Duration // 0 disables the timeout
	RedisURL           string
	JWTSecret          string
	AIProvider         string
	PronProvider       string
	PronURL            string
	PronAPIKey         string
	AIBaseURL          string
	AIModel            string
	AIAPIKey           string
	CoverImageAPIKey   string
	CoverImageModel    string
	LocalizationURL    string
	LocalizationToken  string
	AIDisableThinking  bool
	PaymentProvider    string
	ZarinpalMerchantID string
	ZarinpalSandbox    bool
	FreeDailyLimit     int
	GemUnlockCost      int
	PriceMonthlyToman  int
	PriceYearlyToman   int
	BillingCallbackURL string
	BillingSuccessURL  string
	BillingFailURL     string
	CORSOrigins        []string
	AdminEmails        []string
	AdminPassword      string
	// AdminBootstrap explicitly opts in to creating the FIRST admin account
	// at startup (only when no admin exists; never promotes an account).
	AdminBootstrap bool
	AccessTTL      time.Duration
	RefreshTTL     time.Duration

	// Private database snapshots for administrator downloads.
	DatabaseBackupURL     string
	DatabaseBackupDir     string
	DatabaseBackupPGDump  string
	DatabaseBackupTimeout time.Duration
	// media / object storage
	MediaDir               string
	RecordingsDir          string
	RecordingRetentionDays int
	MediaPublicURL         string
	MediaCDNBaseURL        string
	MediaMaxBytes          int64
	S3Endpoint             string
	S3Region               string
	S3Bucket               string
	S3Prefix               string
	S3AccessKey            string
	S3SecretKey            string
	S3Secure               bool
	S3PublicRead           bool
	// live classes (WebRTC signaling + ICE)
	StunURL    string
	TurnURL    string
	TurnTLSURL string
	TurnSecret string
	TurnTTL    int
	// class reminders
	ReminderLeadMin     int
	ReminderIntervalSec int
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func Load() Config {
	return Config{
		Env:                    env("APP_ENV", ""),
		HTTPPort:               env("HTTP_PORT", "8080"),
		DatabaseURL:            env("DATABASE_URL", "postgres://postgres@localhost:5432/leksuu?sslmode=disable"),
		DBMaxConns:             envInt("DB_MAX_CONNS", 25),
		DBMinConns:             envInt("DB_MIN_CONNS", 2),
		DBMaxConnLifetime:      time.Duration(envInt("DB_MAX_CONN_LIFETIME_MIN", 30)) * time.Minute,
		DBMaxConnIdleTime:      time.Duration(envInt("DB_MAX_CONN_IDLE_MIN", 5)) * time.Minute,
		DBStatementTimeout:     time.Duration(envInt("DB_STATEMENT_TIMEOUT_MS", 10000)) * time.Millisecond,
		RedisURL:               env("REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:              env("JWT_SECRET", "dev-only-change-me"),
		AIProvider:             env("AI_PROVIDER", "stub"),
		PronProvider:           env("PRON_PROVIDER", "stub"),
		PronURL:                env("PRON_URL", ""),
		PronAPIKey:             env("PRON_API_KEY", ""),
		AIBaseURL:              env("AI_BASE_URL", ""),
		AIModel:                env("AI_MODEL", ""),
		AIAPIKey:               env("AI_API_KEY", ""),
		CoverImageAPIKey:       env("COVER_IMAGE_API_KEY", ""),
		CoverImageModel:        env("COVER_IMAGE_MODEL", "gpt-image-2.5-flare"),
		LocalizationURL:        env("LOCALIZATION_ADMIN_URL", ""),
		LocalizationToken:      env("LOCALIZATION_ADMIN_TOKEN", ""),
		AIDisableThinking:      env("AI_DISABLE_THINKING", "true") != "false",
		PaymentProvider:        env("PAYMENT_PROVIDER", "stub"),
		ZarinpalMerchantID:     env("ZARINPAL_MERCHANT_ID", ""),
		ZarinpalSandbox:        env("ZARINPAL_SANDBOX", "") == "true",
		FreeDailyLimit:         atoiDefault(env("FREE_DAILY_LIMIT", "2")),
		GemUnlockCost:          atoiDefault(env("GEM_UNLOCK_COST", "50")),
		PriceMonthlyToman:      atoiDefault(env("PRICE_MONTHLY_TOMAN", "99000")),
		PriceYearlyToman:       atoiDefault(env("PRICE_YEARLY_TOMAN", "890000")),
		BillingCallbackURL:     env("BILLING_CALLBACK_URL", "http://localhost:8080/api/v1/billing/callback"),
		BillingSuccessURL:      env("BILLING_SUCCESS_URL", "http://localhost:3000/fa/billing/success"),
		BillingFailURL:         env("BILLING_FAIL_URL", "http://localhost:3000/fa/billing/fail"),
		CORSOrigins:            splitList(env("CORS_ORIGIN", "http://localhost:3000,https://leksuu.ir,https://www.leksuu.ir")),
		AdminEmails:            splitList(env("ADMIN_EMAILS", "")),
		AdminPassword:          env("ADMIN_PASSWORD", ""),
		AdminBootstrap:         env("ADMIN_BOOTSTRAP", "") == "true",
		AccessTTL:              15 * time.Minute,
		RefreshTTL:             30 * 24 * time.Hour,
		DatabaseBackupURL:      env("DATABASE_BACKUP_URL", ""),
		DatabaseBackupDir:      env("DATABASE_BACKUP_DIR", "/data/backups"),
		DatabaseBackupPGDump:   env("DATABASE_BACKUP_PG_DUMP", "pg_dump"),
		DatabaseBackupTimeout:  time.Duration(atoiDefault(env("DATABASE_BACKUP_TIMEOUT_MINUTES", "30"))) * time.Minute,
		MediaDir:               env("MEDIA_DIR", "./media-data"),
		RecordingsDir:          env("RECORDINGS_DIR", "./recordings-tmp"),
		RecordingRetentionDays: atoiDefault(env("RECORDING_RETENTION_DAYS", "0")),
		MediaPublicURL:         env("MEDIA_PUBLIC_URL", "http://localhost:8080"),
		MediaCDNBaseURL:        env("MEDIA_CDN_BASE_URL", ""),
		MediaMaxBytes:          int64(atoiDefault(env("MEDIA_MAX_MB", "50"))) * 1024 * 1024,
		S3Endpoint:             env("S3_ENDPOINT", ""),
		S3Region:               env("S3_REGION", "us-east-1"),
		S3Bucket:               env("S3_BUCKET", ""),
		S3Prefix:               env("S3_PREFIX", ""),
		S3AccessKey:            env("S3_ACCESS_KEY", ""),
		S3SecretKey:            env("S3_SECRET_KEY", ""),
		S3Secure:               env("S3_SECURE", "true") != "false",
		// Default false: a bucket is private unless its owner deliberately opened
		// it, and guessing otherwise would hand every object to anyone with a URL.
		S3PublicRead: env("S3_PUBLIC_READ", "false") == "true",
		// Without at least one STUN server the browser only gathers host
		// candidates, so media never crosses two different networks — the room
		// connects but every remote tile stays black. Ship reachable defaults.
		StunURL:             env("STUN_URL", "stun:stun.cloudflare.com:3478,stun:stun.l.google.com:19302"),
		TurnURL:             env("TURN_URL", ""),
		TurnTLSURL:          env("TURN_TLS_URL", ""),
		TurnSecret:          env("TURN_SECRET", ""),
		TurnTTL:             atoiDefault(env("TURN_TTL_SECONDS", "86400")),
		ReminderLeadMin:     atoiDefault(env("REMINDER_LEAD_MIN", "15")),
		ReminderIntervalSec: atoiDefault(env("REMINDER_INTERVAL_SEC", "60")),
	}
}

// DefaultAdminPassword is the development bootstrap password. Production never
// creates an account with it (see app.New).
const DefaultAdminPassword = "leksuu-admin"

// knownEnvs are the only APP_ENV values the process will start with. An
// unset or typo'd APP_ENV refuses to start instead of silently falling back
// to development defaults (placeholder JWT secret, stub payments, default
// admin) on a real deployment.
var knownEnvs = map[string]bool{
	"development": true, "dev": true, "local": true, "test": true,
	"staging": true, "production": true, "prod": true,
}

// IsProduction reports whether production guards apply. Fail-closed: every
// environment that is not explicitly development/test/local counts as
// production (staging included).
func (c Config) IsProduction() bool {
	switch strings.ToLower(strings.TrimSpace(c.Env)) {
	case "development", "dev", "local", "test":
		return false
	}
	return true
}

// placeholderSecrets are example values shipped in docs and compose files.
var placeholderSecrets = map[string]bool{
	"": true, "dev-only-change-me": true, "change-me-in-prod": true, "change_me": true, "changeme": true, "change-me": true,
}

// Validate refuses a configuration that is unsafe to run in production: tokens
// signed with a published example secret could be forged by anyone. Other
// development defaults are neutralized at wiring time instead (simulated
// payments are disabled, the default admin password is never used).
func (c Config) Validate() error {
	if !knownEnvs[strings.ToLower(strings.TrimSpace(c.Env))] {
		return fmt.Errorf("config: APP_ENV must be set explicitly to one of development|test|staging|production (got %q); refusing to guess", c.Env)
	}
	if c.DatabaseBackupDir != "" && c.MediaDir != "" {
		backup, err := filepath.Abs(c.DatabaseBackupDir)
		if err != nil {
			return errors.New("config: invalid database backup directory")
		}
		media, err := filepath.Abs(c.MediaDir)
		if err != nil {
			return errors.New("config: invalid media directory")
		}
		relative, err := filepath.Rel(media, backup)
		if err != nil || relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
			return errors.New("config: database backups must be stored outside the publicly served media directory")
		}
	}
	if !c.IsProduction() {
		return nil
	}
	if c.S3PublicRead {
		return errors.New("config: S3_PUBLIC_READ must be false for licensed Film and Music delivery")
	}
	if c.MediaCDNBaseURL != "" {
		u, err := url.Parse(c.MediaCDNBaseURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("config: MEDIA_CDN_BASE_URL must be an https origin with no path or query")
		}
	}
	// A real gateway must send paying users back to this site, not localhost.
	if strings.EqualFold(c.PaymentProvider, "zarinpal") {
		for name, u := range map[string]string{
			"BILLING_CALLBACK_URL": c.BillingCallbackURL,
			"BILLING_SUCCESS_URL":  c.BillingSuccessURL,
			"BILLING_FAIL_URL":     c.BillingFailURL,
		} {
			if !strings.HasPrefix(u, "https://") || strings.Contains(u, "localhost") || strings.Contains(u, "127.0.0.1") {
				return fmt.Errorf("config: %s must be this site's public https address when PAYMENT_PROVIDER=zarinpal (got %q)", name, u)
			}
		}
		if strings.TrimSpace(c.ZarinpalMerchantID) == "" {
			return errors.New("config: ZARINPAL_MERCHANT_ID is required when PAYMENT_PROVIDER=zarinpal")
		}
	}
	if placeholderSecrets[strings.ToLower(strings.TrimSpace(c.JWTSecret))] || len(strings.TrimSpace(c.JWTSecret)) < 32 {
		return errors.New("config: JWT_SECRET is empty, a placeholder, or shorter than 32 characters; set a long random secret for production")
	}
	// The payment stub approves purchases without charging. In production the
	// operator must choose a real gateway or explicitly disable payments.
	switch strings.ToLower(strings.TrimSpace(c.PaymentProvider)) {
	case "zarinpal":
		// Sandbox is for the explicit staging environment only.
		if c.ZarinpalSandbox && strings.ToLower(strings.TrimSpace(c.Env)) != "staging" {
			return errors.New("config: ZARINPAL_SANDBOX=true is only allowed with APP_ENV=staging (test gateway moves no money)")
		}
	case "disabled":
		// Explicitly no payments: acceptable.
	default:
		return fmt.Errorf("config: PAYMENT_PROVIDER=%q is not allowed in production; set zarinpal or disabled", c.PaymentProvider)
	}
	for _, e := range c.AdminEmails {
		if e == "admin@leksuu.app" {
			return errors.New("config: ADMIN_EMAILS contains the published default admin@leksuu.app; use your own admin email")
		}
	}
	if c.AdminBootstrap {
		if len(c.AdminEmails) == 0 {
			return errors.New("config: ADMIN_BOOTSTRAP=true requires ADMIN_EMAILS (the first admin's email)")
		}
		if c.AdminPassword == "" || c.AdminPassword == DefaultAdminPassword || len([]rune(c.AdminPassword)) < 12 {
			return errors.New("config: ADMIN_BOOTSTRAP=true requires ADMIN_PASSWORD of at least 12 characters (not the published default)")
		}
	}
	return nil
}

// splitList parses a comma-separated env value into a trimmed, lowercased list.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(strings.ToLower(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func atoiDefault(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

// envInt reads an integer env var, falling back to def when unset or
// unparsable. An explicit "0" is honoured (DB_STATEMENT_TIMEOUT_MS=0 is
// the documented way to disable the statement timeout), while a typo can
// never silently turn a safety limit off.
func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// DBPool returns the pool settings clamped to sane bounds, whatever the
// environment (or a hand-built Config) contained: 25 max / 2 min
// connections for one API container, 30m lifetime, 5m idle, and a 10s
// statement timeout. The timeout bounds runaway queries on the request
// path; it is per-statement, not per-transaction. If a legitimate bulk
// import ever needs longer statements, raise DB_STATEMENT_TIMEOUT_MS
// (or set it to 0 to disable) rather than removing the guard for all.
func (c Config) DBPool() (maxConns, minConns int, lifetime, idleTime, statementTimeout time.Duration) {
	maxConns = c.DBMaxConns
	if maxConns <= 0 {
		maxConns = 25
	}
	if maxConns > 100 {
		maxConns = 100
	}
	minConns = c.DBMinConns
	if minConns < 0 {
		minConns = 0
	}
	if minConns > maxConns {
		minConns = maxConns
	}
	lifetime = c.DBMaxConnLifetime
	if lifetime <= 0 {
		lifetime = 30 * time.Minute
	}
	idleTime = c.DBMaxConnIdleTime
	if idleTime <= 0 {
		idleTime = 5 * time.Minute
	}
	statementTimeout = c.DBStatementTimeout
	if statementTimeout < 0 {
		statementTimeout = 10 * time.Second
	}
	return maxConns, minConns, lifetime, idleTime, statementTimeout
}
