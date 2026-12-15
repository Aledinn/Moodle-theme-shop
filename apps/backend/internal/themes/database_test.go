package themes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductionDatabaseConfigurationFailsClosed(t *testing.T) {
	t.Setenv("SHOP_PROFILE", "production")
	t.Setenv("PGHOST", "db.moodle-shop-production.svc.cluster.local")
	t.Setenv("PGPORT", "26257")
	t.Setenv("PGDATABASE", "mydb")
	t.Setenv("PGUSER", "shop_app")
	t.Setenv("PGSSLMODE", "verify-full")
	t.Setenv("PGSSLROOTCERT", "")
	t.Setenv("PGSSLCERT", "")
	t.Setenv("PGSSLKEY", "")

	invalidPEM := filepath.Join(t.TempDir(), "credentials")
	const canary = "sensitive configuration canary"
	if err := os.WriteFile(invalidPEM, []byte(canary), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		setting, value, want string
	}{
		{"PGUSER", "root", "PGUSER=shop_app"},
		{"PGHOST", "/tmp", "PGHOST"},
		{"PGPORT", "", "PGPORT"},
		{"PGDATABASE", "", "PGDATABASE"},
		{"PGSSLMODE", "", "verify-full"},
		{"PGSSLMODE", "require", "verify-full"},
		{"PGSSLMODE", "disable", "verify-full"},
		{"PGSSLROOTCERT", "", "PGSSLROOTCERT"},
		{"PGSSLROOTCERT", invalidPEM, "PGSSLCERT"},
	} {
		t.Run(tc.setting+"-"+tc.want+"-"+filepath.Base(tc.value), func(t *testing.T) {
			t.Setenv(tc.setting, tc.value)
			_, err := productionDatabaseConfig()
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), canary) {
				t.Fatal("expected a safe production configuration error for", tc.setting)
			}
		})
	}
	t.Setenv("PGSSLROOTCERT", invalidPEM)
	t.Setenv("PGSSLCERT", invalidPEM)
	if _, err := productionDatabaseConfig(); err == nil || !strings.Contains(err.Error(), "PGSSLKEY") {
		t.Fatal("expected missing key to prevent startup")
	}
	t.Setenv("PGSSLKEY", invalidPEM)
	if _, err := productionDatabaseConfig(); err == nil || !strings.Contains(err.Error(), "no valid certificates") {
		t.Fatal("expected malformed CA to prevent startup")
	}
}
