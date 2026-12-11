//go:build !nosqliteimport

// REMOVE IN THE RELEASE AFTER THE ONE THAT INTRODUCES IT (Postgres only),
// together with modernc.org/sqlite in go.mod and cmd/nodevas/legacy_import.go.
//
// Package legacysqlite is the one-time importer of a workspace's old SQLite
// database (<workspace>/.vised/nodevas.db) into PostgreSQL. It is the only
// package that links modernc.org/sqlite, and only into a binary built without
// the nosqliteimport tag; serve calls it in-process, before the hub starts,
// and `nodevas db import-sqlite` runs it by hand.
//
// It imports when the file exists, it has not been imported before
// (legacy_imports), and every importable table in the target is empty. All
// rows and the legacy_imports marker commit in one transaction; then the file
// and its -wal/-shm sidecars are renamed *.imported, never deleted.
//
// Serve's import (MaybeImport) takes the file's content only. A workspace
// folder is as likely cloned, downloaded or synced as the notes in it, so the
// file in it can be anyone's, and whoever wrote it would choose whom the hub
// trusts: it leaves out sign-ins, runners and their tokens, two-factor
// secrets, project roles and every setting but a person's chosen project
// (copilot.settings names the copilot's endpoint, key source and bypass),
// leaves out what no SQLite release wrote, and ends work that was under way.
// Those choices are made in Go and PostgreSQL, never by a query on the file,
// since its author also decides what its tables return. A file that holds
// accounts, a team hub's, it does not import at all, nor one whose schema
// holds a view, a trigger or a virtual table no release wrote. The import by
// hand (MaybeImportAll, Import: `nodevas db import-sqlite`) takes everything,
// for a file the person running it knows is their own.
//
// The file itself is never opened: it (and its WAL, which can hold rows not
// yet checkpointed into it) is copied to a temporary directory and the copy
// is read, so the original stays byte for byte what it was.
package legacysqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"nodevas/internal/db"
)

// SkipEnv lets serve start although an import failed or is pending, marking
// the file skipped.
const SkipEnv = "NODEVAS_SKIP_SQLITE_IMPORT"

// ImportedSuffix is appended to the file and its sidecars after an import.
const ImportedSuffix = ".imported"

var (
	// ErrNotImplemented is no longer returned; it is kept for tests that
	// assert a result is a real one and not a stub.
	ErrNotImplemented = errors.New("legacysqlite: not implemented")
	// ErrTargetNotEmpty refuses an import into a database that already holds
	// operational rows.
	ErrTargetNotEmpty = errors.New("legacysqlite: the PostgreSQL database already holds data")
	// ErrHasAccounts refuses serve's import of a file that holds accounts:
	// a team hub's, whose sign-ins only the import by hand brings along.
	ErrHasAccounts = errors.New("legacysqlite: the file holds accounts, which only `nodevas db import-sqlite` imports")
	// ErrNotWrittenByARelease refuses serve's import of a file whose schema
	// holds what no release wrote: a view, a trigger, or a virtual table
	// other than search_fts. Only the import by hand takes it.
	ErrNotWrittenByARelease = errors.New("legacysqlite: the file holds a view, trigger or virtual table that no Nodevas release wrote, " +
		"so it was changed by hand; only `nodevas db import-sqlite` imports it")
)

// Tables is every operational table, parents before children: the import
// order. search_* (rebuilt from Markdown), schema_migrations and
// legacy_imports are not imported.
var Tables = []string{
	"accounts",
	"audit_events",
	"settings",
	"sessions",
	"copilot_conversations",
	"copilot_entries",
	"agent_messages",
	"agent_asks",
	"runners",
	"runner_tokens",
	"runs",
	"run_events",
	"agent_message_files",
	"run_changes",
	"run_merges",
	"run_budgets",
	"run_routes",
	"run_pipelines",
	"session_changes",
	"agent_session_usage",
	"usage_prices",
	"project_members",
	"autopilot_runs",
	"autopilot_tasks",
	"review_votes",
	"account_totp",
	"account_recovery_codes",
	"copilot_followups",
	"run_role_settings",
	// 0028_agent_analytics: newer than any SQLite file, so never present in
	// one; listed so an import still finds the target empty.
	"copilot_usage",
	"agent_session_actions",
	"run_evidence",
	"autopilot_qa_rounds",
	"run_verdicts",
	"analytics_settings",
	"route_picks",
	"analytics_dismissed",
	// 0036_run_workspace: newer than any SQLite file too.
	"run_workspace_actions",
	// 0039_account_preferences: and this.
	"account_preferences",
}

// Result is what MaybeImport or Import did.
type Result struct {
	// Source is the SQLite file.
	Source string
	// Imported is true when rows were copied by this call.
	Imported bool
	// AlreadyImported is true when legacy_imports already named the file.
	AlreadyImported bool
	// Renamed is true when the file and its sidecars now end in .imported.
	Renamed bool
	// Present is true when the file exists but the target is not empty (the
	// NAS case): nothing was imported, db.legacy_sqlite_present was logged.
	Present bool
	// Skipped is true when SkipEnv kept the file from being imported.
	Skipped bool
	// Counts is rows copied per table.
	Counts map[string]int
	// LeftOut is rows serve's import did not copy, per table; for settings,
	// the keys it left out.
	LeftOut map[string]int
	// LeftOutColumns are columns no SQLite release had ("table.column") that
	// the file holds and serve's import did not copy.
	LeftOutColumns []string
	// Stopped is rows serve's import ended, per table: work under way, and
	// conversations in a mode that skips asking.
	Stopped map[string]int
}

// scope is how much of a file an import takes.
type scope int

const (
	// everything is the import by hand, for a file the person running it
	// knows is their own.
	everything scope = iota
	// contentOnly is serve's import, of whatever file is in the workspace.
	contentOnly
)

// trustTables are what serve's import leaves out whole: whoever wrote the
// file would know their secrets or choose whom the hub trusts. Serve refuses
// a file that has accounts, but that count is asked of the file, and the
// file's author decides what each query returns (see releaseSchema), so
// accounts are never copied either.
var trustTables = map[string]bool{
	"accounts":               true, // who may sign in, with which password
	"sessions":               true, // sign-in tokens
	"runners":                true, // machines that take jobs; the built-in one registers itself again
	"runner_tokens":          true, // and the tokens they connect with
	"account_totp":           true, // authenticator secrets
	"account_recovery_codes": true, // recovery codes
	"project_members":        true, // who may read or change a project
}

// newerTables and newerColumns are what PostgreSQL releases added after the
// last SQLite one (0025): no file a release wrote holds them, so serve's
// import leaves them at their defaults. Some carry trust: hub_notice marks
// the hub's own notice of a person's decision, which agents read unescaped,
// and auto_routing picks agents by itself. secfix_legacy_import_test.go
// checks both lists against the 0025 fixture.
var (
	newerTables = map[string]bool{
		"copilot_usage": true, "agent_session_actions": true, "run_evidence": true, "autopilot_qa_rounds": true,
		"run_verdicts": true, "analytics_settings": true, "route_picks": true, "analytics_dismissed": true,
		"run_workspace_actions": true, "account_preferences": true,
	}
	newerColumns = map[string][]string{
		"runs": {"cost_usd", "cost_estimated", "cost_settled", "node_type", "acceptance_count", "workspace",
			"workspace_commit", "is_global", "branch_slug", "no_pr", "origin", "decline_code", "draft", "failure_code"},
		"agent_session_usage": {"run_id"},
		"agent_asks": {"kind", "options", "answer", "run_id", "tool", "tool_input", "expires_at", "run_key",
			"tool_input_truncated"},
		"agent_messages":  {"hub_notice"},
		"run_changes":     {"patch_pruned"},
		"copilot_entries": {"data"},
	}
)

// leaveOutSettings deletes, from the rows serve's import copied, every
// setting but a person's chosen project (account.<id>.current_project; ! escapes
// LIKE's _). SQLite releases also wrote copilot.settings, the copilot's
// provider, endpoint, key source and whether bypassPermissions is allowed,
// which would send the copilot's key and the boards to whoever wrote the
// file; and a key no release reads today could be read by a later one. It
// runs in PostgreSQL on the copied keys, not as a filter on the file: a view
// in the file could show the filter one key and the copy another.
const leaveOutSettings = `DELETE FROM settings WHERE key NOT LIKE 'account.%.current!_project' ESCAPE '!' RETURNING key`

// stopNote is why serve's import ended a row.
const stopNote = "stopped by the automatic import of this workspace's old SQLite database"

// stampLayout is the runs store's timestamp (internal/runs).
const stampLayout = "2006-01-02T15:04:05.000000Z07:00"

// stops end what serve's import copied that would start or go on by itself:
// the runners it ran on are left out, so it could never finish here, and a
// hub that never ran it has no business resuming it (the autopilot resumes
// live runs at start; a copilot follow-up writes to the board). Each row
// ends in a status the hub's own code writes. A conversation goes back to
// asking before every write. args gets the note, a timestamp and the time in
// Unix milliseconds.
var stops = []struct {
	table, stmt string
	args        func(note, stamp string, millis int64) []any
}{
	{"runs", `UPDATE runs SET status = 'cancelled', error = $1, retry_at = '', finished_at = $2
WHERE status IN ('queued', 'offered', 'running')`, func(n, s string, _ int64) []any { return []any{n, s} }},
	{"autopilot_runs", `UPDATE autopilot_runs SET status = 'cancelled', reason = $1, updated_at = $2, finished_at = $2
WHERE status IN ('running', 'paused')`, func(n, s string, _ int64) []any { return []any{n, s} }},
	{"run_pipelines", `UPDATE run_pipelines SET status = 'cancelled', reason = $1, updated_at = $2
WHERE status = 'running'`, func(n, s string, _ int64) []any { return []any{n, s} }},
	{"run_merges", `UPDATE run_merges SET status = 'expired', reason = $1, finished_at = $2
WHERE status = 'pending'`, func(n, s string, _ int64) []any { return []any{n, s} }},
	{"agent_asks", `UPDATE agent_asks SET status = 'expired', decided_at = $1
WHERE status = 'pending'`, func(_, _ string, m int64) []any { return []any{m} }},
	{"copilot_followups", `UPDATE copilot_followups SET status = 'dropped', delivered_at = $1
WHERE status = 'pending'`, func(_, _ string, m int64) []any { return []any{m} }},
	{"copilot_conversations", `UPDATE copilot_conversations SET mode = 'default'
WHERE mode <> 'default'`, func(string, string, int64) []any { return nil }},
}

// TableReport compares one table between the file and the database.
type TableReport struct {
	Name       string
	InFile     int
	InDatabase int
	// OnlyInFile lists primary keys present in the file and not in the
	// database: rows written during a fallback, for example.
	OnlyInFile []string
}

// Report is `nodevas db import-sqlite --report`.
type Report struct {
	Source string
	Tables []TableReport
}

// testHookAfterTable, when set, runs after each table is copied inside the
// import transaction; an error aborts the import. Tests only.
var testHookAfterTable func(table string, tx *sql.Tx) error

// SourcePath is the workspace's legacy SQLite file.
func SourcePath(root string) string { return db.PathFor(root) }

// sidecars are the file and the SQLite files that travel with it.
var sidecars = []string{"", "-wal", "-shm"}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// key is how legacy_imports names a source: its absolute path.
func key(source string) string {
	if abs, err := filepath.Abs(source); err == nil {
		return abs
	}
	return source
}

// MaybeImport is serve's startup step: import the content of the
// workspace's SQLite file if there is one to import (see the package
// comment), retry a rename an earlier import could not finish, and otherwise
// do nothing. A file that holds accounts is ErrHasAccounts.
func MaybeImport(ctx context.Context, target *db.DB, root string) (Result, error) {
	return maybeImport(ctx, target, root, contentOnly)
}

// MaybeImportAll is `nodevas db import-sqlite`: MaybeImport's steps, taking
// all of the file.
func MaybeImportAll(ctx context.Context, target *db.DB, root string) (Result, error) {
	return maybeImport(ctx, target, root, everything)
}

func maybeImport(ctx context.Context, target *db.DB, root string, s scope) (Result, error) {
	source := SourcePath(root)
	result := Result{Source: source}
	if !fileExists(source) {
		return result, nil
	}
	status, err := marker(ctx, target, source)
	if err != nil {
		return result, err
	}
	switch status {
	case "imported":
		result.AlreadyImported = true
		result.Renamed, err = rename(source)
		return result, err
	case "skipped":
		result.Skipped = true
		return result, nil
	}
	if value := strings.TrimSpace(os.Getenv(SkipEnv)); value != "" && value != "0" && value != "false" {
		result.Skipped = true
		return result, markSkipped(ctx, target, source)
	}
	empty, err := targetEmpty(ctx, target.Writer())
	if err != nil {
		return result, err
	}
	if !empty {
		result.Present = true
		slog.Warn("a legacy SQLite database is present but the PostgreSQL database already holds data; it was not imported. "+
			"Compare them with `nodevas db import-sqlite --report` before deleting the file",
			slog.String("event.code", "db.legacy_sqlite_present"), slog.String("path", source))
		return result, nil
	}
	imported, err := importFile(ctx, target, source, s)
	if err != nil {
		return imported, err
	}
	imported.Renamed, err = rename(source)
	return imported, err
}

// marker is the file's legacy_imports status: "imported", "skipped" or "".
func marker(ctx context.Context, target *db.DB, source string) (string, error) {
	var status string
	err := target.Writer().QueryRowContext(ctx,
		`SELECT status FROM legacy_imports WHERE source = $1`, key(source)).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("legacy_imports: %w", err)
	}
	return status, nil
}

func markSkipped(ctx context.Context, target *db.DB, source string) error {
	_, err := target.Writer().ExecContext(ctx, `
INSERT INTO legacy_imports (source, source_sha256, status, imported_at, counts)
VALUES ($1, '', 'skipped', $2, '{}')
ON CONFLICT (source) DO NOTHING`, key(source), db.Now())
	if err != nil {
		return fmt.Errorf("legacy_imports: %w", err)
	}
	slog.Warn("the legacy SQLite database was not imported ("+SkipEnv+" is set); "+
		"import it by hand with `nodevas db import-sqlite`",
		slog.String("event.code", "db.legacy_sqlite_skipped"), slog.String("path", source))
	return nil
}

// rename moves the file and its sidecars aside. A file already renamed is
// not an error.
func rename(source string) (bool, error) {
	var errs []error
	for _, suffix := range sidecars {
		from := source + suffix
		if !fileExists(from) {
			continue
		}
		if err := os.Rename(from, from+ImportedSuffix); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return false, fmt.Errorf("the import is committed but %s could not be renamed (it will be retried at the next start): %w", source, err)
	}
	return !fileExists(source), nil
}

func targetEmpty(ctx context.Context, handle interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	for _, table := range Tables {
		var any int
		err := handle.QueryRowContext(ctx, `SELECT 1 FROM `+table+` LIMIT 1`).Scan(&any)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", table, err)
		}
		return false, nil
	}
	return true, nil
}

// snapshot copies source and its WAL into a temporary directory and opens
// the copy. The caller removes the directory.
func snapshot(source string) (*sql.DB, string, error) {
	dir, err := os.MkdirTemp("", "nodevas-legacy-")
	if err != nil {
		return nil, "", err
	}
	copyPath := filepath.Join(dir, "nodevas.db")
	for _, suffix := range []string{"", "-wal"} {
		if !fileExists(source + suffix) {
			continue
		}
		if err := copyFile(source+suffix, copyPath+suffix); err != nil {
			os.RemoveAll(dir)
			return nil, "", err
		}
	}
	handle, err := sql.Open("sqlite", "file:"+filepath.ToSlash(copyPath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		os.RemoveAll(dir)
		return nil, "", err
	}
	handle.SetMaxOpenConns(1)
	var n int
	if err := handle.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		handle.Close()
		os.RemoveAll(dir)
		return nil, "", fmt.Errorf("%s is not a readable SQLite database: %w", source, err)
	}
	return handle, dir, nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// pgColumn is one column of a target table.
type pgColumn struct {
	name     string
	dataType string
	identity bool
}

func pgColumns(ctx context.Context, tx *sql.Tx, table string) ([]pgColumn, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT column_name, data_type, identity_generation IS NOT NULL
FROM information_schema.columns
WHERE table_schema = 'public' AND table_name = $1
ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgColumn
	for rows.Next() {
		var column pgColumn
		if err := rows.Scan(&column.name, &column.dataType, &column.identity); err != nil {
			return nil, err
		}
		out = append(out, column)
	}
	return out, rows.Err()
}

// sqliteColumns is the table's columns in the file, nil when the table does
// not exist there (an older schema).
func sqliteColumns(handle *sql.DB, table string) (map[string]bool, error) {
	rows, err := handle.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	if len(columns) == 0 {
		return nil, rows.Err()
	}
	return columns, rows.Err()
}

func quote(identifier string) string { return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"` }

// convert turns a SQLite value into what the PostgreSQL column takes.
func convert(value any, dataType string) (any, error) {
	if value == nil {
		return nil, nil
	}
	text := func() string {
		switch v := value.(type) {
		case string:
			return v
		case []byte:
			return string(v)
		case int64:
			return strconv.FormatInt(v, 10)
		case float64:
			return strconv.FormatFloat(v, 'g', -1, 64)
		case bool:
			return strconv.FormatBool(v)
		}
		return fmt.Sprint(value)
	}
	switch dataType {
	case "integer", "bigint", "smallint":
		switch v := value.(type) {
		case int64:
			return v, nil
		case float64:
			return int64(v), nil
		case bool:
			if v {
				return int64(1), nil
			}
			return int64(0), nil
		}
		return strconv.ParseInt(strings.TrimSpace(text()), 10, 64)
	case "double precision", "real", "numeric":
		switch v := value.(type) {
		case float64:
			return v, nil
		case int64:
			return float64(v), nil
		}
		return strconv.ParseFloat(strings.TrimSpace(text()), 64)
	case "boolean":
		switch v := value.(type) {
		case int64:
			return v != 0, nil
		case bool:
			return v, nil
		}
		return strconv.ParseBool(strings.TrimSpace(text()))
	case "bytea":
		if b, ok := value.([]byte); ok {
			return b, nil
		}
		return []byte(text()), nil
	}
	// PostgreSQL text cannot hold NUL; SQLite text can.
	return strings.ReplaceAll(text(), "\x00", ""), nil
}

// Import copies all of source into target unconditionally of
// legacy_imports, but refuses a non-empty target with ErrTargetNotEmpty. It
// is the import by hand; serve imports through MaybeImport.
func Import(ctx context.Context, target *db.DB, source string) (Result, error) {
	return importFile(ctx, target, source, everything)
}

func importFile(ctx context.Context, target *db.DB, source string, s scope) (Result, error) {
	result := Result{Source: source, Counts: map[string]int{}}
	if !fileExists(source) {
		return result, fmt.Errorf("legacysqlite: %s does not exist", source)
	}
	digest, err := fileSHA256(source)
	if err != nil {
		return result, err
	}
	handle, dir, err := snapshot(source)
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(dir)
	defer handle.Close()
	if s == contentOnly {
		if err := releaseSchema(ctx, handle); err != nil {
			return result, err
		}
		// Accounts decide who may sign in, with which password and second
		// factor. Leaving them out would start a team hub with nobody who
		// can sign in, in a database too full for the import by hand.
		accounts, err := fileRows(ctx, handle, "accounts")
		if err != nil {
			return result, err
		}
		if accounts > 0 {
			return result, fmt.Errorf("%w (%d)", ErrHasAccounts, accounts)
		}
		result.LeftOut, result.Stopped = map[string]int{}, map[string]int{}
	}

	tx, err := target.Writer().BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	// The whole file is copied in this one transaction: a large NAS import
	// outlasts the writer's per-request timeouts.
	if _, err := tx.ExecContext(ctx, db.NoTimeouts+`; SET LOCAL idle_in_transaction_session_timeout = 0`); err != nil {
		return result, err
	}
	empty, err := targetEmpty(ctx, tx)
	if err != nil {
		return result, err
	}
	if !empty {
		return result, ErrTargetNotEmpty
	}
	var leftOutSettings []string
	for _, table := range Tables {
		var n int
		var err error
		switch {
		case s == contentOnly && (trustTables[table] || newerTables[table]):
			if n, err = fileRows(ctx, handle, table); err == nil && n > 0 {
				result.LeftOut[table] = n
			}
			n = 0
		case s == contentOnly:
			n, err = copyContent(ctx, handle, tx, table, &result)
		default:
			n, err = copyTable(ctx, handle, tx, table, nil)
		}
		if err != nil {
			return Result{Source: source}, fmt.Errorf("legacysqlite: import %s: %w", table, err)
		}
		if n > 0 {
			result.Counts[table] = n
		}
		if testHookAfterTable != nil {
			if err := testHookAfterTable(table, tx); err != nil {
				return Result{Source: source}, err
			}
		}
	}
	if s == contentOnly {
		if leftOutSettings, err = deleteSettings(ctx, tx); err != nil {
			return Result{Source: source}, fmt.Errorf("legacysqlite: leave out settings: %w", err)
		}
		if len(leftOutSettings) > 0 {
			result.LeftOut["settings"] = len(leftOutSettings)
			if result.Counts["settings"] -= len(leftOutSettings); result.Counts["settings"] <= 0 {
				delete(result.Counts, "settings")
			}
		}
		now := time.Now().UTC()
		for _, stop := range stops {
			done, err := tx.ExecContext(ctx, stop.stmt, stop.args(stopNote, now.Format(stampLayout), now.UnixMilli())...)
			if err != nil {
				return Result{Source: source}, fmt.Errorf("legacysqlite: stop %s: %w", stop.table, err)
			}
			if n, _ := done.RowsAffected(); n > 0 {
				result.Stopped[stop.table] = int(n)
			}
		}
	}
	counts, _ := json.Marshal(result.Counts)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO legacy_imports (source, source_sha256, status, imported_at, counts)
VALUES ($1, $2, 'imported', $3, $4)
ON CONFLICT (source) DO UPDATE SET source_sha256 = excluded.source_sha256, status = 'imported',
    imported_at = excluded.imported_at, counts = excluded.counts`,
		key(source), digest, db.Now(), string(counts)); err != nil {
		return Result{Source: source}, fmt.Errorf("legacy_imports: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Result{Source: source}, err
	}
	committed = true
	result.Imported = true
	slog.Info("imported the legacy SQLite database",
		slog.String("event.code", "db.legacy_sqlite_imported"), slog.String("path", source),
		slog.Any("counts", result.Counts))
	if len(result.LeftOut) > 0 || len(result.LeftOutColumns) > 0 || len(result.Stopped) > 0 {
		if len(leftOutSettings) > 20 {
			leftOutSettings = append(leftOutSettings[:20], fmt.Sprintf("… (%d more)", len(leftOutSettings)-20))
		}
		slog.Warn("the automatic import took the old database's content only: a file in a workspace folder can be anyone's, "+
			"so it left out sign-ins, runners and the settings that decide whom this hub trusts, and stopped work that was under way. "+
			"Choose the copilot's settings again in Settings if you had changed them; the built-in runner registers itself again",
			slog.String("event.code", "db.legacy_sqlite_left_out"), slog.String("path", source),
			slog.Any("left_out", result.LeftOut), slog.Any("settings", leftOutSettings),
			slog.Any("columns", result.LeftOutColumns), slog.Any("stopped", result.Stopped))
	}
	return result, nil
}

// copyContent is copyTable for serve's import: the columns no SQLite release
// had keep their defaults, and are listed in result when the file has them.
func copyContent(ctx context.Context, handle *sql.DB, tx *sql.Tx, table string, result *Result) (int, error) {
	present, err := sqliteColumns(handle, table)
	if err != nil {
		return 0, err
	}
	skip := map[string]bool{}
	for _, column := range newerColumns[table] {
		skip[column] = true
		if present[column] {
			result.LeftOutColumns = append(result.LeftOutColumns, table+"."+column)
		}
	}
	return copyTable(ctx, handle, tx, table, skip)
}

// deleteSettings runs leaveOutSettings and returns the keys it deleted.
func deleteSettings(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, leaveOutSettings)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, rows.Err()
}

// releaseSchema refuses, with ErrNotWrittenByARelease, a file whose schema
// holds a view, a trigger or a virtual table other than search_fts: no
// release wrote one. A view runs its author's SQL anew in every query,
// random() included, so the import's counts and its copy could each see
// different rows (a virtual table can read one too); a trigger runs nothing
// while the file is only read, but marks a file changed by hand as surely.
// pragma_table_list reports what SQLite built from the schema, whatever
// sqlite_master's type column says.
func releaseSchema(ctx context.Context, handle *sql.DB) error {
	rows, err := handle.QueryContext(ctx, `SELECT name, type FROM pragma_table_list WHERE schema = 'main' ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return err
		}
		if kind == "view" || kind == "virtual" && name != "search_fts" {
			found = append(found, kind+" "+name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var triggers int
	if err := handle.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger'`).Scan(&triggers); err != nil {
		return err
	}
	if triggers > 0 {
		found = append(found, fmt.Sprintf("%d triggers", triggers))
	}
	if len(found) > 0 {
		return fmt.Errorf("%w (%s)", ErrNotWrittenByARelease, strings.Join(found, ", "))
	}
	return nil
}

// fileRows counts a table's rows in the file, 0 when the file predates the
// table. It is only for a report or a refusal: nothing it counts is copied.
func fileRows(ctx context.Context, handle *sql.DB, table string) (int, error) {
	present, err := sqliteColumns(handle, table)
	if err != nil || present == nil {
		return 0, err
	}
	var n int
	err = handle.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(table)).Scan(&n)
	return n, err
}

// copyTable copies one table's rows and checks the count. Columns in skip
// keep their defaults.
func copyTable(ctx context.Context, handle *sql.DB, tx *sql.Tx, table string, skip map[string]bool) (int, error) {
	present, err := sqliteColumns(handle, table)
	if err != nil {
		return 0, err
	}
	if present == nil {
		return 0, nil // the file predates this table
	}
	columns, err := pgColumns(ctx, tx, table)
	if err != nil {
		return 0, err
	}
	var selected []pgColumn
	var selectList []string
	identity := false
	for _, column := range columns {
		switch {
		case skip[column.name]:
			continue // left at the column default
		case present[column.name]:
			selectList = append(selectList, quote(column.name))
		case column.name == "rowid":
			// SQLite's implicit rowid: the creation order accounts.rowid
			// keeps.
			selectList = append(selectList, "rowid")
		default:
			continue // added after the file's schema: the column default
		}
		selected = append(selected, column)
		identity = identity || column.identity
	}
	if len(selected) == 0 {
		return 0, nil
	}
	rows, err := handle.QueryContext(ctx, `SELECT `+strings.Join(selectList, ", ")+` FROM `+quote(table)+` ORDER BY rowid`)
	if err != nil {
		// A WITHOUT ROWID table has no rowid to order by.
		rows, err = handle.QueryContext(ctx, `SELECT `+strings.Join(selectList, ", ")+` FROM `+quote(table))
		if err != nil {
			return 0, err
		}
	}
	defer rows.Close()

	names := make([]string, len(selected))
	for i, column := range selected {
		names[i] = quote(column.name)
	}
	prefix := `INSERT INTO ` + quote(table) + ` (` + strings.Join(names, ", ") + `)`
	if identity {
		prefix += ` OVERRIDING SYSTEM VALUE`
	}
	prefix += ` VALUES `
	batchRows := min(500, 60000/len(selected))

	copied := 0
	var batch []any
	pending := 0
	flush := func() error {
		if pending == 0 {
			return nil
		}
		var values strings.Builder
		n := 1
		for r := 0; r < pending; r++ {
			if r > 0 {
				values.WriteString(", ")
			}
			values.WriteByte('(')
			for c := range selected {
				if c > 0 {
					values.WriteString(", ")
				}
				values.WriteString("$" + strconv.Itoa(n))
				n++
			}
			values.WriteByte(')')
		}
		if _, err := tx.ExecContext(ctx, prefix+values.String(), batch...); err != nil {
			return err
		}
		copied += pending
		batch, pending = batch[:0], 0
		return nil
	}
	for rows.Next() {
		raw := make([]any, len(selected))
		pointers := make([]any, len(selected))
		for i := range raw {
			pointers[i] = &raw[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return 0, err
		}
		for i, column := range selected {
			value, err := convert(raw[i], column.dataType)
			if err != nil {
				return 0, fmt.Errorf("%s.%s: %w", table, column.name, err)
			}
			batch = append(batch, value)
		}
		pending++
		if pending >= batchRows {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := flush(); err != nil {
		return 0, err
	}

	var inFile, inTarget int
	if err := handle.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(table)).Scan(&inFile); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(table)).Scan(&inTarget); err != nil {
		return 0, err
	}
	if inFile != inTarget || inTarget != copied {
		return 0, fmt.Errorf("%d rows in the file, %d copied, %d in the database", inFile, copied, inTarget)
	}
	// Identity sequences continue after the largest imported value.
	for _, column := range selected {
		if !column.identity {
			continue
		}
		if _, err := tx.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence($1, $2), coalesce(max(`+quote(column.name)+`), 0) + 1, false) FROM `+quote(table),
			table, column.name); err != nil {
			return 0, fmt.Errorf("sequence %s.%s: %w", table, column.name, err)
		}
	}
	return copied, nil
}

// BuildReport compares source with target table by table.
func BuildReport(ctx context.Context, target *db.DB, source string) (Report, error) {
	report := Report{Source: source}
	handle, dir, err := snapshot(source)
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(dir)
	defer handle.Close()
	for _, table := range Tables {
		present, err := sqliteColumns(handle, table)
		if err != nil {
			return report, err
		}
		if present == nil {
			continue
		}
		entry := TableReport{Name: table}
		if err := handle.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(table)).Scan(&entry.InFile); err != nil {
			return report, err
		}
		if err := target.Writer().QueryRowContext(ctx, `SELECT count(*) FROM `+quote(table)).Scan(&entry.InDatabase); err != nil {
			return report, err
		}
		keys, err := primaryKey(ctx, target, table)
		if err != nil {
			return report, err
		}
		usable := len(keys) > 0
		for _, k := range keys {
			usable = usable && present[k]
		}
		if usable {
			inFile, err := keyValues(ctx, handle, table, keys)
			if err != nil {
				return report, err
			}
			inDB, err := keyValues(ctx, target.Writer(), table, keys)
			if err != nil {
				return report, err
			}
			seen := map[string]bool{}
			for _, k := range inDB {
				seen[k] = true
			}
			for _, k := range inFile {
				if !seen[k] {
					entry.OnlyInFile = append(entry.OnlyInFile, k)
				}
			}
			sort.Strings(entry.OnlyInFile)
		}
		report.Tables = append(report.Tables, entry)
	}
	return report, nil
}

func primaryKey(ctx context.Context, target *db.DB, table string) ([]string, error) {
	rows, err := target.Writer().QueryContext(ctx, `
SELECT a.attname
FROM pg_index i
JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
WHERE i.indrelid = ('public.' || $1)::regclass AND i.indisprimary
ORDER BY array_position(i.indkey, a.attnum)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		keys = append(keys, name)
	}
	return keys, rows.Err()
}

// keyValues lists a table's primary keys as text, columns joined with "/".
func keyValues(ctx context.Context, handle *sql.DB, table string, keys []string) ([]string, error) {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = quote(k)
	}
	rows, err := handle.QueryContext(ctx, `SELECT `+strings.Join(quoted, ", ")+` FROM `+quote(table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		raw := make([]any, len(keys))
		pointers := make([]any, len(keys))
		for i := range raw {
			pointers[i] = &raw[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		parts := make([]string, len(keys))
		for i, value := range raw {
			text, _ := convert(value, "text")
			parts[i] = fmt.Sprint(text)
		}
		out = append(out, strings.Join(parts, "/"))
	}
	return out, rows.Err()
}
