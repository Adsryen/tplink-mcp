package mcpserver

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Adsryen/tplink-mcp/internal/client"
)

// Config is the MCP server configuration. Credentials come from the
// environment or an explicit dotenv file and are never written anywhere.
type Config struct {
	Endpoint       string
	Username       string
	Password       string
	EnvFile        string
	Insecure       bool
	AllowLegacyTLS bool
	// AllowWrite gates every mutating tool. It defaults to false so a freshly
	// started server can only read unless the operator opts in explicitly.
	AllowWrite bool
	// AutoBackup snapshots the router configuration before each write. It is
	// enabled by default and can be turned off with TPLINK_MCP_AUTO_BACKUP=false.
	AutoBackup bool
	// BackupDir overrides the local backup directory.
	BackupDir string
	// AllowRestore gates config_restore in addition to AllowWrite.
	AllowRestore bool
	Timeout      time.Duration
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envBoolDefault(key string, fallback bool) bool {
	value, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(value) == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// ConfigFromEnv reads TPLINK_ROUTER_* connection settings and the
// TPLINK_MCP_ALLOW_WRITE write gate.
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		Endpoint:       envOr("TPLINK_ROUTER_ENDPOINT", "https://192.168.1.1"),
		Username:       strings.TrimSpace(os.Getenv("TPLINK_ROUTER_USERNAME")),
		Password:       os.Getenv("TPLINK_ROUTER_PASSWORD"),
		EnvFile:        strings.TrimSpace(os.Getenv("TPLINK_ROUTER_ENV_FILE")),
		Insecure:       envBool("TPLINK_ROUTER_INSECURE_SKIP_VERIFY"),
		AllowLegacyTLS: envBool("TPLINK_ROUTER_ALLOW_LEGACY_TLS"),
		AllowWrite:     envBool("TPLINK_MCP_ALLOW_WRITE"),
		AutoBackup:     envBoolDefault("TPLINK_MCP_AUTO_BACKUP", true),
		BackupDir:      strings.TrimSpace(os.Getenv("TPLINK_MCP_BACKUP_DIR")),
		AllowRestore:   envBool("TPLINK_MCP_ALLOW_RESTORE"),
		Timeout:        30 * time.Second,
	}
	if raw := strings.TrimSpace(os.Getenv("TPLINK_ROUTER_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return cfg, errors.New("TPLINK_ROUTER_TIMEOUT must be a positive duration such as 30s")
		}
		cfg.Timeout = timeout
	}
	if cfg.EnvFile != "" && (cfg.Username == "" || cfg.Password == "") {
		values, err := client.LoadEnvFile(cfg.EnvFile)
		if err != nil {
			return cfg, fmt.Errorf("TPLINK_ROUTER_ENV_FILE: %w", err)
		}
		if cfg.Username == "" {
			cfg.Username = strings.TrimSpace(values["USERNAME"])
		}
		if cfg.Password == "" {
			cfg.Password = values["PASSWORD"]
		}
	}
	if cfg.Username == "" || cfg.Password == "" {
		return cfg, errors.New("router credentials are required: set TPLINK_ROUTER_USERNAME/TPLINK_ROUTER_PASSWORD or TPLINK_ROUTER_ENV_FILE")
	}
	return cfg, nil
}
