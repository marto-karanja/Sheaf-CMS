// Package db opens SQLite files with the pragmas the CMS relies on and runs
// embedded migrations.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: no C toolchain needed
)

//go:embed migrations
var migrations embed.FS

// Pair is one SQLite file opened twice: a single-connection writer (SQLite
// allows one writer at a time) and a small pool of readers (WAL mode lets
// them run alongside the writer).
type Pair struct {
	W *sql.DB
	R *Reader
}

// Reader is the read pool. It keeps prepared statements for the queries it
// sees, because SQLite parsing is a large share of a page render.
type Reader struct {
	*sql.DB
	mu    sync.Mutex
	stmts map[string]*sql.Stmt
}

// maxStmts bounds the cache; queries built with a variable number of
// placeholders past it run unprepared.
const maxStmts = 512

func (r *Reader) stmt(ctx context.Context, query string) *sql.Stmt {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.stmts[query]; ok {
		return st
	}
	if r.stmts == nil || len(r.stmts) >= maxStmts {
		return nil
	}
	st, err := r.DB.PrepareContext(ctx, query)
	if err != nil {
		return nil // let the plain call report the error
	}
	r.stmts[query] = st
	return st
}

// QueryContext runs a cached prepared statement.
func (r *Reader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if st := r.stmt(ctx, query); st != nil {
		return st.QueryContext(ctx, args...)
	}
	return r.DB.QueryContext(ctx, query, args...)
}

// QueryRowContext runs a cached prepared statement.
func (r *Reader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if st := r.stmt(ctx, query); st != nil {
		return st.QueryRowContext(ctx, args...)
	}
	return r.DB.QueryRowContext(ctx, query, args...)
}

// Close closes the statements and the pool.
func (r *Reader) Close() error {
	r.mu.Lock()
	for _, st := range r.stmts {
		st.Close()
	}
	r.stmts = nil
	r.mu.Unlock()
	return r.DB.Close()
}

const pragmas = "?_pragma=busy_timeout(5000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=foreign_keys(1)" +
	"&_pragma=synchronous(NORMAL)" +
	"&_txlock=immediate"

// Open opens path as a writer/reader pair.
func Open(path string, readers int) (*Pair, error) {
	if readers < 1 {
		readers = 1
	}
	dsn := filepath.ToSlash(path) + pragmas
	w, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxIdleTime(0)
	if err := w.Ping(); err != nil {
		w.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	r, err := sql.Open("sqlite", dsn)
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(readers)
	r.SetMaxIdleConns(readers)
	r.SetConnMaxIdleTime(5 * time.Minute)
	return &Pair{W: w, R: &Reader{DB: r, stmts: map[string]*sql.Stmt{}}}, nil
}

// Close closes both handles.
func (p *Pair) Close() error {
	rerr := p.R.Close()
	if err := p.W.Close(); err != nil {
		return err
	}
	return rerr
}

// Migrate applies the numbered .sql files in migrations/<set> that are newer
// than the file's PRAGMA user_version. Each file runs in its own transaction.
func Migrate(p *Pair, set string) error {
	dir := "migrations/" + set
	entries, err := fs.ReadDir(migrations, dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".sql" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var current int
	if err := p.W.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	for i, name := range names {
		n := i + 1
		if n <= current {
			continue
		}
		body, err := fs.ReadFile(migrations, dir+"/"+name)
		if err != nil {
			return err
		}
		tx, err := p.W.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s/%s: %w", set, name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", n)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Now returns the current time in the format stored in every table.
func Now() string { return FormatTime(time.Now()) }

// FormatTime formats t as UTC RFC 3339 (second precision).
func FormatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ParseTime parses a stored timestamp; empty or invalid gives the zero time.
func ParseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
