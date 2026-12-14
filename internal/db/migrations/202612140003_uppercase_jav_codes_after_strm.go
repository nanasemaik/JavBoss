package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddNamedMigrationContext("202612140003_uppercase_jav_codes_after_strm.go", uppercaseJavCodesAfterStrm, irreversibleMigration)
}

// The fork's earlier .strm builds used goose version 202612120002 for the
// empty-folder migration, the same version upstream later used for
// uppercase_jav_codes. Databases created by those builds would therefore
// skip the upstream uppercase migration. Repeating the same idempotent
// normalization here guarantees it runs for every database.
func uppercaseJavCodesAfterStrm(ctx context.Context, tx *sql.Tx) error {
	return execStatements(ctx, tx,
		`DROP INDEX IF EXISTS idx_jav_code_nocase`,
		`UPDATE OR IGNORE jav SET code = UPPER(TRIM(code)) WHERE code <> UPPER(TRIM(code))`,
	)
}
