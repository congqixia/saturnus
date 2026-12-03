package report

import (
	"strings"
	"testing"
	"time"

	"saturnus/internal/store"
)

// clearReportEnv unsets every variable the report config reads so tests are
// hermetic.
func clearReportEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"SATURNUS_REPORT_ENABLED",
		"SATURNUS_REPORT_ORGS",
		"SATURNUS_REPORT_ORGS_FILE",
		"SATURNUS_REPORT_COLLECTORS",
		"SATURNUS_REPORT_CHIRON_BIN",
		"SATURNUS_REPORT_INTERVAL",
		"SATURNUS_REPORT_TIMEOUT",
		"SATURNUS_REPORT_BACKFILL_ON_START",
		"SATURNUS_REPORT_DRY_RUN",
		"SATURNUS_REPORT_RECIPIENT_OPEN_IDS",
		"SATURNUS_REPORT_CHAT_IDS",
		"SATURNUS_REPORT_REPORT_MODE_GROUPS",
		"SATURNUS_REPORT_OPS_TOKEN",
		"SATURNUS_REPORT_OPS_BASE",
		"SATURNUS_COMMAND_ALLOWED_USERS",
		"CHIRON_OPS_TOKEN",
		"CHIRON_OPS_BASE",
		"OPS_KEY_CN",
	} {
		t.Setenv(name, "")
	}
}

func TestLoadDisabledDefaults(t *testing.T) {
	clearReportEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled {
		t.Fatal("expected disabled module")
	}
	if cfg.GlobalOpsToken != "" || cfg.GlobalOpsBase != "" {
		t.Fatalf("expected no global token/base, got %q / %q", cfg.GlobalOpsToken, cfg.GlobalOpsBase)
	}
	if cfg.ChironBin != "chiron" {
		t.Fatalf("chiron bin = %q, want chiron", cfg.ChironBin)
	}
	if cfg.Interval != 15*time.Minute {
		t.Fatalf("interval = %v, want 15m", cfg.Interval)
	}
	if len(cfg.Collectors) != 1 || cfg.Collectors[0] != "changes" {
		t.Fatalf("collectors = %#v, want [changes]", cfg.Collectors)
	}
}

func TestLoadGlobalToken(t *testing.T) {
	clearReportEnv(t)
	t.Setenv("SATURNUS_REPORT_ENABLED", "1")
	t.Setenv("SATURNUS_REPORT_OPS_TOKEN", "tok-global")
	t.Setenv("SATURNUS_REPORT_OPS_BASE", "https://ops.global")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GlobalOpsToken != "tok-global" || cfg.GlobalOpsBase != "https://ops.global" {
		t.Fatalf("global token/base = %q / %q", cfg.GlobalOpsToken, cfg.GlobalOpsBase)
	}
}

func TestLoadAmbientFallback(t *testing.T) {
	clearReportEnv(t)
	t.Setenv("SATURNUS_REPORT_ENABLED", "1")
	t.Setenv("CHIRON_OPS_TOKEN", "tok-ambient")
	t.Setenv("CHIRON_OPS_BASE", "https://ops.ambient")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GlobalOpsToken != "tok-ambient" || cfg.GlobalOpsBase != "https://ops.ambient" {
		t.Fatalf("ambient fallback not applied: %#v", cfg)
	}
}

func TestResolveOps(t *testing.T) {
	clearReportEnv(t)
	t.Setenv("OPS_KEY_CN", "tok-from-env")
	t.Setenv("SATURNUS_REPORT_OPS_TOKEN", "tok-global")
	t.Setenv("SATURNUS_REPORT_OPS_BASE", "https://ops.global")
	t.Setenv("CHIRON_OPS_TOKEN", "tok-ambient")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	// An item's ops_token_env reference wins.
	got := cfg.ResolveOps(store.ReportItem{OpsTokenEnv: "OPS_KEY_CN", OpsBase: "https://ops.cn"})
	if got.Token != "tok-from-env" || got.Base != "https://ops.cn" {
		t.Fatalf("env-ref resolution = %#v", got)
	}

	// A literal ops_token beats the global fallback.
	got = cfg.ResolveOps(store.ReportItem{OpsToken: "tok-literal"})
	if got.Token != "tok-literal" || got.Base != "https://ops.global" {
		t.Fatalf("literal resolution = %#v", got)
	}

	// Nothing per-item -> global (which beats ambient).
	got = cfg.ResolveOps(store.ReportItem{})
	if got.Token != "tok-global" || got.Base != "https://ops.global" {
		t.Fatalf("global fallback = %#v", got)
	}

	// An unset env reference falls through to the literal.
	t.Setenv("OPS_KEY_CN", "")
	got = cfg.ResolveOps(store.ReportItem{OpsTokenEnv: "OPS_KEY_CN", OpsToken: "tok-literal"})
	if got.Token != "tok-literal" {
		t.Fatalf("empty env-ref should fall through to literal, got %q", got.Token)
	}
}

func TestResolveOpsAmbientOnly(t *testing.T) {
	clearReportEnv(t)
	t.Setenv("CHIRON_OPS_TOKEN", "tok-ambient")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.ResolveOps(store.ReportItem{})
	if got.Token != "tok-ambient" {
		t.Fatalf("ambient resolution = %#v", got)
	}
	// Nothing at all -> empty token.
	clearReportEnv(t)
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ResolveOps(store.ReportItem{}); got.Token != "" {
		t.Fatalf("expected empty token, got %q", got.Token)
	}
}

func TestLoadStrictInterval(t *testing.T) {
	clearReportEnv(t)
	t.Setenv("SATURNUS_REPORT_INTERVAL", "banana")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SATURNUS_REPORT_INTERVAL") {
		t.Fatalf("expected invalid interval error, got %v", err)
	}
	// Zero interval is allowed (disables scheduling).
	clearReportEnv(t)
	t.Setenv("SATURNUS_REPORT_INTERVAL", "0")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval != 0 {
		t.Fatalf("interval = %v, want 0", cfg.Interval)
	}
}
