package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/jackc/pgx/v5"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://reviewer:reviewer@localhost:5432/codereview"
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	migrations := []struct {
		name string
		file string
	}{
		{"001_create_tables", "migrations/001_create_tables.sql"},
	}

	// Create migrations tracking table
	_, err = conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name VARCHAR(256) PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	if err != nil {
		log.Fatalf("create schema_migrations: %v", err)
	}

	for _, m := range migrations {
		var exists bool
		err := conn.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, m.name,
		).Scan(&exists)
		if err != nil {
			log.Fatalf("check migration %s: %v", m.name, err)
		}
		if exists {
			fmt.Printf("  skip%s (already applied)\n", m.name)
			continue
		}

		sql, err := os.ReadFile(m.file)
		if err != nil {
			log.Fatalf("read %s: %v", m.file, err)
		}

		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			log.Fatalf("apply %s: %v", m.name, err)
		}

		if _, err := conn.Exec(ctx,
			`INSERT INTO schema_migrations (name) VALUES ($1)`, m.name,
		); err != nil {
			log.Fatalf("record migration %s: %v", m.name, err)
		}
		fmt.Printf("  apply %s\n", m.name)
	}
	fmt.Println("Migrations complete.")
}
