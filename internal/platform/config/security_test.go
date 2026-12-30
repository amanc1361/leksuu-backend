package config

import "testing"

func prodConfig() Config {
	return Config{
		Env: "production", JWTSecret: "a-very-long-random-secret-value-1234567890",
		PaymentProvider: "zarinpal", ZarinpalMerchantID: "11111111-2222-3333-4444-555555555555",
		BillingCallbackURL: "https://leksuu.ir/api/v1/billing/callback",
		BillingSuccessURL:  "https://leksuu.ir/fa/billing/success",
		BillingFailURL:     "https://leksuu.ir/fa/billing/fail",
	}
}

func TestEnvMustBeExplicitAndKnown(t *testing.T) {
	for _, env := range []string{"", "prodution", "live", "PROD "} {
		c := prodConfig()
		c.Env = env
		if env == "PROD " {
			if err := c.Validate(); err != nil {
				t.Fatalf("env %q should be accepted: %v", env, err)
			}
			continue
		}
		if err := c.Validate(); err == nil {
			t.Fatalf("env %q must refuse to start", env)
		}
	}
	// Staging gets production guards (fail-closed).
	c := prodConfig()
	c.Env = "staging"
	c.JWTSecret = "dev-only-change-me"
	if !c.IsProduction() || c.Validate() == nil {
		t.Fatal("staging must be guarded like production")
	}
}

func TestProductionGuards(t *testing.T) {
	if err := prodConfig().Validate(); err != nil {
		t.Fatalf("valid prod config rejected: %v", err)
	}
	cases := map[string]func(*Config){
		"placeholder jwt":  func(c *Config) { c.JWTSecret = "dev-only-change-me" },
		"short jwt":        func(c *Config) { c.JWTSecret = "short" },
		"stub payment":     func(c *Config) { c.PaymentProvider = "stub" },
		"empty payment":    func(c *Config) { c.PaymentProvider = "" },
		"zarinpal sandbox": func(c *Config) { c.ZarinpalSandbox = true },
		"default admin":    func(c *Config) { c.AdminEmails = []string{"admin@leksuu.app"} },
		"bootstrap no pw": func(c *Config) {
			c.AdminBootstrap = true
			c.AdminEmails = []string{"boss@x.com"}
		},
		"bootstrap default pw": func(c *Config) {
			c.AdminBootstrap = true
			c.AdminEmails = []string{"boss@x.com"}
			c.AdminPassword = DefaultAdminPassword
		},
		"bootstrap no email": func(c *Config) {
			c.AdminBootstrap = true
			c.AdminPassword = "longbootstrap123"
		},
	}
	for name, mutate := range cases {
		c := prodConfig()
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: production config must be refused", name)
		}
	}
	// Explicitly disabled payments and a proper bootstrap are fine.
	c := prodConfig()
	c.PaymentProvider = "disabled"
	c.AdminBootstrap = true
	c.AdminEmails = []string{"boss@x.com"}
	c.AdminPassword = "longbootstrap123"
	if err := c.Validate(); err != nil {
		t.Fatalf("disabled payments + bootstrap rejected: %v", err)
	}
}
