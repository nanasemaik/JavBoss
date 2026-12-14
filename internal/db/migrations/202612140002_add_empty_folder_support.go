package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddNamedMigrationContext("202612140002_add_empty_folder_support.go", addEmptyFolderSupport, irreversibleMigration)
}

func addEmptyFolderSupport(ctx context.Context, tx *sql.Tx) error {
	return addColumnIfMissing(ctx, tx, "video_location", "is_empty_folder", `numeric NOT NULL DEFAULT 0`)
}
