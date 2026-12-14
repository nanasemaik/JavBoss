package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddNamedMigrationContext("202612140001_add_strm_support.go", addStrmSupport, irreversibleMigration)
}

func addStrmSupport(ctx context.Context, tx *sql.Tx) error {
	if err := addColumnIfMissing(ctx, tx, "directory", "strm_writeback_enabled", `numeric NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := addColumnIfMissing(ctx, tx, "video_location", "strm_target", `text NOT NULL DEFAULT ""`); err != nil {
		return err
	}
	if err := addColumnIfMissing(ctx, tx, "video_location", "strm_available", `numeric NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	return addColumnIfMissing(ctx, tx, "video_location", "strm_scrape_failed", `numeric NOT NULL DEFAULT 0`)
}
