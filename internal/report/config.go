package report

import (
	"fmt"
	"os"
	"strings"
	"time"

	"saturnus/internal/store"
)

// OpsCredentials holds the resolved Ops API credentials for one item. The
// token is only ever injected into a subprocess environment; it is never
// logged or rendered.
type OpsCredentials struct {
	Token string
	Base  string
}

// Item is one collector item with its resolved credentials. An item is the
// unit a collector watches; for the changes collector the item ID is the org
// ID.
type Item struct {
	ID  string
	Ops OpsCredentials
}

// Config is the report module configuration. The watched items are not part
// of it: they are command-configured and persisted in report_items.
type Config struct {
	Enabled            bool
	ChironBin          string
	Interval           time.Duration
	Timeout            time.Duration
	Collectors         []string
	BackfillOnStart    bool
	DryRun             bool
	RecipientOpenIDs   []string
	RecipientChatIDs   []string
	ReportModeGroups   bool
	CommandAllowedUser []string
	// GlobalOpsToken / GlobalOpsBase are the module-level Ops credential
	// fallbacks (SATURNUS_REPORT_OPS_TOKEN/BASE, then ambient CHIRON_*);
	// items without per-item credentials fall back to these.
	GlobalOpsToken string
	GlobalOpsBase  string
}

// Load parses the report module configuration from the environment. Items
// themselves come from the store; only the module-level fallbacks are read
// here.
func Load() (Config, error) {
	cfg := Config{}
	cfg.Enabled = os.Getenv("SATURNUS_REPORT_ENABLED") == "1"
	cfg.ChironBin = os.Getenv("SATURNUS_REPORT_CHIRON_BIN")
	if cfg.ChironBin == "" {
		cfg.ChironBin = "chiron"
	}
	var err error
	if cfg.Interval, err = strictDuration("SATURNUS_REPORT_INTERVAL", 15*time.Minute, true); err != nil {
		return cfg, err
	}
	if cfg.Timeout, err = strictDuration("SATURNUS_REPORT_TIMEOUT", time.Minute, false); err != nil {
		return cfg, err
	}
	cfg.Collectors = splitCSV(os.Getenv("SATURNUS_REPORT_COLLECTORS"))
	if len(cfg.Collectors) == 0 {
		cfg.Collectors = []string{"changes"}
	}
	cfg.BackfillOnStart = os.Getenv("SATURNUS_REPORT_BACKFILL_ON_START") == "1"
	cfg.DryRun = os.Getenv("SATURNUS_REPORT_DRY_RUN") == "1"
	cfg.RecipientOpenIDs = splitCSV(os.Getenv("SATURNUS_REPORT_RECIPIENT_OPEN_IDS"))
	cfg.RecipientChatIDs = splitCSV(os.Getenv("SATURNUS_REPORT_CHAT_IDS"))
	cfg.ReportModeGroups = os.Getenv("SATURNUS_REPORT_REPORT_MODE_GROUPS") == "1"
	cfg.CommandAllowedUser = splitCSV(os.Getenv("SATURNUS_COMMAND_ALLOWED_USERS"))

	cfg.GlobalOpsToken = os.Getenv("SATURNUS_REPORT_OPS_TOKEN")
	if cfg.GlobalOpsToken == "" {
		cfg.GlobalOpsToken = os.Getenv("CHIRON_OPS_TOKEN")
	}
	cfg.GlobalOpsBase = os.Getenv("SATURNUS_REPORT_OPS_BASE")
	if cfg.GlobalOpsBase == "" {
		cfg.GlobalOpsBase = os.Getenv("CHIRON_OPS_BASE")
	}
	return cfg, nil
}

// ResolveOps resolves one stored item's credentials, first non-empty wins:
// ops_token_env's environment value, then the literal ops_token, then the
// module-level fallback. The base is ops_base, then the module-level fallback.
func (c Config) ResolveOps(it store.ReportItem) OpsCredentials {
	token := ""
	if it.OpsTokenEnv != "" {
		token = os.Getenv(it.OpsTokenEnv)
	}
	if token == "" {
		token = it.OpsToken
	}
	if token == "" {
		token = c.GlobalOpsToken
	}
	base := it.OpsBase
	if base == "" {
		base = c.GlobalOpsBase
	}
	return OpsCredentials{Token: token, Base: base}
}

// strictDuration parses a positive (or, when allowZero, zero-or-positive)
// duration from an environment variable.
func strictDuration(name string, fallback time.Duration, allowZero bool) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 || (!allowZero && d == 0) {
		return 0, fmt.Errorf("invalid %s: %q", name, value)
	}
	return d, nil
}

// splitCSV splits a comma-separated value, trimming spaces and dropping empty
// entries.
func splitCSV(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
