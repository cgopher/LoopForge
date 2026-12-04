package repo

import (
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func clearMySQLEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{envMySQLDSN, envMySQLHost, envMySQLPort, envMySQLUser, envMySQLPassword, envMySQLDatabase} {
		t.Setenv(key, "")
	}
}

func parseResolved(t *testing.T, dsn string) *mysql.Config {
	t.Helper()
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("resolved DSN %q does not parse: %v", dsn, err)
	}
	return cfg
}

func TestResolveMySQLDSNPrecedence(t *testing.T) {
	clearMySQLEnv(t)
	t.Setenv(envMySQLDSN, "envuser:envpass@tcp(env-host:3307)/envdb")
	t.Setenv(envMySQLHost, "component-host")
	t.Setenv(envMySQLPort, "3308")
	t.Setenv(envMySQLUser, "component-user")
	t.Setenv(envMySQLPassword, "component-pass")
	t.Setenv(envMySQLDatabase, "component-db")

	got, err := resolveMySQLDSN("flaguser:flagpass@tcp(flag-host:3309)/flagdb")
	if err != nil {
		t.Fatal(err)
	}
	if cfg := parseResolved(t, got); cfg.User != "flaguser" || cfg.Addr != "flag-host:3309" || cfg.DBName != "flagdb" {
		t.Fatalf("explicit DSN did not win: %+v", cfg)
	}

	got, err = resolveMySQLDSN("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg := parseResolved(t, got); cfg.User != "envuser" || cfg.Addr != "env-host:3307" || cfg.DBName != "envdb" {
		t.Fatalf("AGENTFLOW_MYSQL_DSN did not win over components: %+v", cfg)
	}
}

func TestResolveMySQLDSNFromComponents(t *testing.T) {
	clearMySQLEnv(t)
	t.Setenv(envMySQLHost, "db.internal")
	t.Setenv(envMySQLPort, "33061")
	t.Setenv(envMySQLUser, "loopforge")
	t.Setenv(envMySQLPassword, "p@ss:w/rd")
	t.Setenv(envMySQLDatabase, "loopforge")

	got, err := resolveMySQLDSN("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseResolved(t, got)
	if cfg.User != "loopforge" || cfg.Passwd != "p@ss:w/rd" || cfg.Addr != "db.internal:33061" || cfg.DBName != "loopforge" {
		t.Fatalf("component DSN = %+v", cfg)
	}
	if !cfg.ParseTime || cfg.Collation != "utf8mb4_unicode_ci" {
		t.Fatalf("component DSN lost the platform defaults: %+v", cfg)
	}
	if !strings.Contains(got, "charset=utf8mb4") {
		t.Fatalf("component DSN = %q, want charset=utf8mb4", got)
	}
}

func TestResolveMySQLDSNComponentDefaults(t *testing.T) {
	clearMySQLEnv(t)
	t.Setenv(envMySQLHost, "only-host")

	got, err := resolveMySQLDSN("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseResolved(t, got)
	if cfg.User != defaultMySQLUser || cfg.Addr != "only-host:"+defaultMySQLPort || cfg.DBName != defaultMySQLDatabase || cfg.Passwd != "" {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
}

func TestResolveMySQLDSNUnset(t *testing.T) {
	clearMySQLEnv(t)
	if got, err := resolveMySQLDSN(""); err == nil || got != "" {
		t.Fatalf("resolveMySQLDSN without any configuration = %q, %v; want an error", got, err)
	}
}

func TestResolveMySQLDSNRejectsInvalidPort(t *testing.T) {
	clearMySQLEnv(t)
	t.Setenv(envMySQLHost, "db.internal")
	for _, port := range []string{"abc", "0", "70000", "-1"} {
		t.Setenv(envMySQLPort, port)
		if got, err := resolveMySQLDSN(""); err == nil || got != "" {
			t.Fatalf("port %q accepted: %q, %v", port, got, err)
		}
	}
}

func TestEnsureDSNParams(t *testing.T) {
	got := ensureDSNParams("u:p@tcp(h:3306)/d")
	for _, want := range []string{"charset=utf8mb4", "collation=utf8mb4_unicode_ci", "parseTime=true", "loc=UTC"} {
		if !strings.Contains(got, want) {
			t.Fatalf("ensureDSNParams added %q to %q", want, got)
		}
	}
	// An operator-set value must not be duplicated.
	fixed := ensureDSNParams("u:p@tcp(h:3306)/d?charset=latin1&parseTime=false")
	if strings.Count(fixed, "charset=") != 1 || strings.Count(fixed, "parseTime=") != 1 {
		t.Fatalf("ensureDSNParams duplicated explicit params: %q", fixed)
	}
}
