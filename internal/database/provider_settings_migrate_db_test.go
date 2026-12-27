package database_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/database"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// A database from before outlets (no outlet_id, the unique index without it) must end up with the
// column and the index rebuilt under its old name: a second unique index left behind would refuse
// an outlet's row that shares a key with its tenant's.
func TestProviderSettingsOutletMigratesInPlace(t *testing.T) {
	db := testdb.Open(t)
	raw, err := sql.Open("pgx", db.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	ctx := context.Background()
	const name = "providersetting_tenant_id_envi_4174d78779cdd3eabfc186faa75339aa"
	for _, stmt := range []string{
		`ALTER TABLE provider_settings DROP COLUMN outlet_id`,
		`CREATE UNIQUE INDEX "` + name + `" ON provider_settings (tenant_id, environment, provider_type, provider_name, key)`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := database.RunMigrations(ctx, db.Client); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var defs []string
	rows, err := raw.QueryContext(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'provider_settings' AND indexdef LIKE 'CREATE UNIQUE%' AND indexname <> 'provider_settings_pkey'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		defs = append(defs, d)
	}
	if len(defs) != 1 || !strings.Contains(defs[0], name) || !strings.Contains(defs[0], "outlet_id") {
		t.Fatalf("unique indexes after migrate = %v, want one, %s with outlet_id", defs, name)
	}
}
