package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

func operatorReport(ctx context.Context, root string, live bool) error {
	db, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3"))
	if err != nil {
		return err
	}
	defer db.Close()
	for {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		s, err := status(tx)
		if err != nil {
			tx.Rollback()
			return err
		}
		rows, err := store.Rows(tx, "SELECT id,status,motor FROM jobs WHERE status IN ('running','pending','retry_wait','needs_review','delivery_uncertain','uncertain','ready') ORDER BY id DESC LIMIT 15")
		tx.Rollback()
		if err != nil {
			return err
		}
		var out strings.Builder
		health := "inativo"
		if _, err := livePID(root); err == nil {
			health = "ativo"
		}
		fmt.Fprintf(&out, "# Murilinho · status operacional\n\n%s · controlador Go %s\n\n%s\n\n", time.Now().Format("02/01/2006 15:04:05"), health, summaryText(s))
		for _, r := range rows {
			fmt.Fprintf(&out, "- #%d · %s · %s\n", store.Int(r["id"]), rules.Clean(r.Str("motor"), 24), rules.Clean(r.Str("status"), 40))
		}
		if !live {
			return base.Save(filepath.Join(root, "STATUS.md"), out.String())
		}
		fmt.Println(out.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}
