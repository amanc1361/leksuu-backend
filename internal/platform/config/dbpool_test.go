package config

import (
	"testing"
	"time"
)

func TestDBPoolDefaultsAndClamps(t *testing.T) {
	// A hand-built zero Config still yields the deliberate defaults,
	// except statement timeout 0 = disabled (Load supplies the 10s
	// default; explicit 0 is the operator's escape hatch).
	maxC, minC, life, idle, stmt := Config{}.DBPool()
	if maxC != 25 || minC != 0 || life != 30*time.Minute || idle != 5*time.Minute || stmt != 0 {
		t.Fatalf("zero config pool = %d/%d %v %v %v", maxC, minC, life, idle, stmt)
	}
	maxC, minC, _, _, stmt = Config{
		DBMaxConns: 10000, DBMinConns: 9999, DBStatementTimeout: -time.Second,
	}.DBPool()
	if maxC != 100 || minC != 100 || stmt != 10*time.Second {
		t.Fatalf("clamped pool = %d/%d stmt=%v", maxC, minC, stmt)
	}
}

func TestDBPoolEnvParsing(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DB_MAX_CONNS", "40")
	t.Setenv("DB_STATEMENT_TIMEOUT_MS", "0") // explicit disable is honoured
	cfg := Load()
	if cfg.DBMaxConns != 40 || cfg.DBStatementTimeout != 0 {
		t.Fatalf("env pool = max %d stmt %v", cfg.DBMaxConns, cfg.DBStatementTimeout)
	}
	// A typo must not silently disable the timeout or zero the pool.
	t.Setenv("DB_MAX_CONNS", "lots")
	t.Setenv("DB_STATEMENT_TIMEOUT_MS", "soon")
	cfg = Load()
	if cfg.DBMaxConns != 25 || cfg.DBStatementTimeout != 10*time.Second {
		t.Fatalf("typo env pool = max %d stmt %v, want defaults", cfg.DBMaxConns, cfg.DBStatementTimeout)
	}
}
