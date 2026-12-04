package repo

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// MySQL connection environment variables. AGENTFLOW_MYSQL_DSN is the full
// driver DSN and wins when it is set; otherwise the discrete variables below
// are combined into one, so an external MySQL can be configured without
// hand-writing the connection string.
const (
	envMySQLDSN      = "AGENTFLOW_MYSQL_DSN"
	envMySQLHost     = "AGENTFLOW_MYSQL_HOST"
	envMySQLPort     = "AGENTFLOW_MYSQL_PORT"
	envMySQLUser     = "AGENTFLOW_MYSQL_USER"
	envMySQLPassword = "AGENTFLOW_MYSQL_PASSWORD"
	envMySQLDatabase = "AGENTFLOW_MYSQL_DATABASE"
)

// Defaults for the discrete variables when they are omitted. The host and port
// point at a local server; the Compose stack overrides all of them through
// LOOPFORGE_DB_* (see compose.yaml).
const (
	defaultMySQLHost     = "127.0.0.1"
	defaultMySQLPort     = "3306"
	defaultMySQLUser     = "loopforge"
	defaultMySQLDatabase = "loopforge"
)

// resolveMySQLDSN resolves the connection string from an explicit value and
// the environment, in that order of precedence:
//
//  1. the explicit argument (for example -mysql-dsn);
//  2. AGENTFLOW_MYSQL_DSN;
//  3. the discrete AGENTFLOW_MYSQL_HOST/PORT/USER/PASSWORD/DATABASE variables.
//
// An empty result is a configuration error, not a reason to invent state
// somewhere else.
func resolveMySQLDSN(explicit string) (string, error) {
	dsn := strings.TrimSpace(explicit)
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv(envMySQLDSN))
	}
	if dsn != "" {
		return ensureDSNParams(dsn), nil
	}
	if !mysqlEnvConfigured() {
		return "", fmt.Errorf("%s 未配置，且未提供 %s/%s/%s/%s/%s：MySQL 是唯一数据源，缺少连接配置时拒绝启动",
			envMySQLDSN, envMySQLHost, envMySQLPort, envMySQLUser, envMySQLPassword, envMySQLDatabase)
	}
	return composeMySQLDSN()
}

// mysqlEnvConfigured reports whether any discrete MySQL variable is non-empty.
func mysqlEnvConfigured() bool {
	for _, key := range []string{envMySQLHost, envMySQLPort, envMySQLUser, envMySQLPassword, envMySQLDatabase} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

// composeMySQLDSN builds a driver DSN from the discrete variables, applying
// the documented defaults. The driver's Config.FormatDSN escapes parameters so
// values such as a password containing ':' or '@' survive parsing.
func composeMySQLDSN() (string, error) {
	port := strings.TrimSpace(os.Getenv(envMySQLPort))
	if port == "" {
		port = defaultMySQLPort
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%s=%q 不是有效端口（1-65535）", envMySQLPort, port)
	}
	cfg := mysql.NewConfig()
	cfg.User = envOr(envMySQLUser, defaultMySQLUser)
	cfg.Passwd = os.Getenv(envMySQLPassword)
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(envOr(envMySQLHost, defaultMySQLHost), port)
	cfg.DBName = envOr(envMySQLDatabase, defaultMySQLDatabase)
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Collation = "utf8mb4_unicode_ci"
	cfg.Params = map[string]string{"charset": "utf8mb4"}
	return cfg.FormatDSN(), nil
}

// ensureDSNParams keeps a hand-written DSN on the platform's utf8mb4/UTC
// contract without duplicating parameters the operator already set.
func ensureDSNParams(dsn string) string {
	if !strings.Contains(dsn, "charset=") {
		if strings.Contains(dsn, "?") {
			dsn += "&charset=utf8mb4&collation=utf8mb4_unicode_ci"
		} else {
			dsn += "?charset=utf8mb4&collation=utf8mb4_unicode_ci"
		}
	}
	if !strings.Contains(dsn, "parseTime=") {
		dsn += "&parseTime=true&loc=UTC"
	}
	return dsn
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
