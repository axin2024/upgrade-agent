package records

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

type DatabaseColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}
type DatabaseIndex struct {
	Name     string `json:"name"`
	Column   string `json:"column"`
	Position int    `json:"position"`
}
type DatabaseMetadata struct {
	Table   string           `json:"table"`
	Columns []DatabaseColumn `json:"columns"`
	Indexes []DatabaseIndex  `json:"indexes"`
}
type LegacyRow struct {
	Key   uint64  `json:"key"`
	Value *string `json:"value"`
}
type DatabaseContractInput struct {
	ASCII         bool             `json:"ascii_target,omitempty"`
	Name          string           `json:"name"`
	Metadata      DatabaseMetadata `json:"metadata"`
	Old           string           `json:"old_column"`
	New           string           `json:"new_column"`
	MigrationRepo string           `json:"migration_repository"`
	MigrationFile string           `json:"migration_file"`
	Consumers     []string         `json:"consumers"`
	WindowSeconds int              `json:"observation_seconds"`
	Rows          []LegacyRow      `json:"masked_rows"`
}
type DatabaseConsumer struct {
	ReadKey    uint64    `json:"read_key,omitempty"`
	ReadDigest string    `json:"read_value_sha256,omitempty"`
	Repository string    `json:"repository"`
	Owner      string    `json:"owner"`
	Snapshot   string    `json:"snapshot"`
	Commit     string    `json:"commit"`
	Hits       []string  `json:"references"`
	Dynamic    bool      `json:"dynamic"`
	Claim      string    `json:"claim,omitempty"`
	Mode       string    `json:"read_mode,omitempty"`
	Version    string    `json:"observed_commit,omitempty"`
	Evidence   string    `json:"evidence,omitempty"`
	Since      time.Time `json:"since,omitzero"`
}
type DatabasePackage struct {
	Stage      string `json:"stage"`
	Baseline   string `json:"baseline"`
	ApprovedBy string `json:"approved_by,omitempty"`
}
type DatabaseException struct {
	Key    uint64 `json:"key"`
	Reason string `json:"reason"`
	Owner  string `json:"owner"`
}
type DatabaseContract struct {
	ASCII         bool                `json:"ascii_target,omitempty"`
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Metadata      DatabaseMetadata    `json:"metadata"`
	Primary       string              `json:"primary_key"`
	Old           string              `json:"old_column"`
	New           string              `json:"new_column"`
	MigrationRepo string              `json:"migration_repository"`
	MigrationFile string              `json:"migration_file"`
	MigrationSHA  string              `json:"migration_sha256"`
	Baseline      string              `json:"baseline"`
	Backup        string              `json:"backup_sha256"`
	Revision      uint64              `json:"revision"`
	Rows          int                 `json:"rows"`
	WindowSeconds int                 `json:"observation_seconds"`
	Consumers     []DatabaseConsumer  `json:"consumers"`
	Packages      []DatabasePackage   `json:"packages"`
	Watermark     uint64              `json:"watermark"`
	Batches       []DatabaseBatch     `json:"batches"`
	Complete      bool                `json:"backfill_complete"`
	Expanded      bool                `json:"expanded"`
	DualReady     bool                `json:"dual_write_ready"`
	Exceptions    []DatabaseException `json:"exceptions"`
	Comparison    string              `json:"comparison_sha256,omitempty"`
	Cleanup       string              `json:"cleanup_draft,omitempty"`
	Recovery      string              `json:"recovery,omitempty"`
}
type DatabaseBatch struct {
	First   uint64 `json:"first"`
	Last    uint64 `json:"last"`
	Updated int    `json:"updated"`
	Skipped int    `json:"skipped"`
}

var dbIdent = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,47}$`)
var dbID = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Database metadata capture has no data-plane queries or write path.
func CaptureDatabaseMetadata(ctx context.Context, db *sql.DB, table string) (DatabaseMetadata, error) {
	var result DatabaseMetadata
	if !dbIdent.MatchString(table) {
		return result, ErrInvalid
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	result.Table = table
	rows, err := tx.QueryContext(ctx, "SELECT COLUMN_NAME,COLUMN_TYPE,IS_NULLABLE='YES' FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? ORDER BY ORDINAL_POSITION", table)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var c DatabaseColumn
		if err = rows.Scan(&c.Name, &c.Type, &c.Nullable); err != nil {
			rows.Close()
			return result, err
		}
		result.Columns = append(result.Columns, c)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, "SELECT INDEX_NAME,COLUMN_NAME,SEQ_IN_INDEX FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME IS NOT NULL ORDER BY INDEX_NAME,SEQ_IN_INDEX", table)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var idx DatabaseIndex
		if err = rows.Scan(&idx.Name, &idx.Column, &idx.Position); err != nil {
			rows.Close()
			return result, err
		}
		result.Indexes = append(result.Indexes, idx)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	if len(result.Columns) == 0 {
		return result, ErrMissing
	}
	return result, tx.Commit()
}
func dbDigest(value any) string      { raw, _ := json.Marshal(value); return snapshot.Digest(raw) }
func dbQuote(name string) string     { return "`" + name + "`" }
func contractTable(id string) string { return dbQuote("ua_rehearsal_" + id) }
func inventoryColumns(in DatabaseContractInput) (string, error) {
	if !dbIdent.MatchString(in.Metadata.Table) || !dbIdent.MatchString(in.Old) || !dbIdent.MatchString(in.New) || strings.EqualFold(in.Old, in.New) {
		return "", ErrInvalid
	}
	var pk string
	for _, idx := range in.Metadata.Indexes {
		if idx.Name == "PRIMARY" {
			if pk != "" || idx.Position != 1 {
				return "", ErrInvalid
			}
			pk = idx.Column
		}
	}
	if !dbIdent.MatchString(pk) || strings.EqualFold(pk, in.Old) || strings.EqualFold(pk, in.New) {
		return "", ErrInvalid
	}
	var pkOK, oldOK bool
	for _, col := range in.Metadata.Columns {
		if strings.EqualFold(col.Name, in.New) {
			return "", ErrConflict
		}
		if col.Name == pk {
			pkOK = slices.Contains([]string{"bigint unsigned", "int unsigned", "bigint", "int"}, strings.ToLower(col.Type))
		}
		if col.Name == in.Old {
			oldOK = strings.EqualFold(col.Type, "varchar(255)")
		}
	}
	if !pkOK || !oldOK {
		return "", fmt.Errorf("%w: requires one integer primary key and a VARCHAR(255) source", ErrInvalid)
	}
	return pk, nil
}
func databaseInventory(ctx context.Context, tx *sql.Tx, i Identity, in DatabaseContractInput) ([]DatabaseConsumer, string, error) {
	var consumers []DatabaseConsumer
	foundations := map[string]bool{}
	word := regexp.MustCompile("(?i)\\b" + regexp.QuoteMeta(in.Old) + "\\b")
	for _, id := range in.Consumers {
		if foundations[id] {
			return nil, "", ErrInvalid
		}
		foundations[id] = true
		repo, err := estateRepository(ctx, tx, i, id)
		if err != nil {
			return nil, "", err
		}
		src, err := readEstateSource(ctx, tx, i, repo, repo.Snapshot)
		if err != nil {
			return nil, "", err
		}
		c := DatabaseConsumer{Repository: id, Owner: repo.Owner, Snapshot: src.Digest, Commit: src.Commit}
		for _, f := range src.Files {
			if !snapshot.Within(f.Path, repo.Policy.Index) || f.Path == in.MigrationFile && id == in.MigrationRepo {
				continue
			}
			for n, line := range strings.Split(f.Content, "\n") {
				if word.MatchString(line) {
					c.Hits = append(c.Hits, fmt.Sprintf("%s:%d", f.Path, n+1))
					if len(c.Hits) >= 100 {
						break
					}
				}
			}
			if len(c.Hits) >= 100 {
				break
			}
		}
		c.Dynamic = len(c.Hits) == 0
		consumers = append(consumers, c)
	}
	repo, err := estateRepository(ctx, tx, i, in.MigrationRepo)
	if err != nil {
		return nil, "", err
	}
	src, err := readEstateSource(ctx, tx, i, repo, repo.Snapshot)
	if err != nil {
		return nil, "", err
	}
	if !snapshot.Within(in.MigrationFile, repo.Policy.Index) {
		return nil, "", ErrDenied
	}
	for _, file := range src.Files {
		if file.Path != in.MigrationFile {
			continue
		}
		// Only an additive single-column expansion can be rehearsed by this adapter.
		normalized := strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSuffix(strings.TrimSpace(file.Content), ";"), "`", "")), " "))
		want := strings.ToLower("ALTER TABLE " + in.Metadata.Table + " ADD COLUMN " + in.New + targetType(in.ASCII))
		if normalized != want {
			var readers []string
			for _, v := range consumers {
				readers = append(readers, v.Repository+" @ "+v.Commit)
			}
			return nil, "", fmt.Errorf("%w: expected %s; dependent consumers %s", ErrConflict, want, strings.Join(readers, ", "))
		}
		return consumers, file.SHA256, nil
	}
	return nil, "", ErrMissing
}
func (s *Store) CreateDatabaseContract(ctx context.Context, i Identity, key string, in DatabaseContractInput) (DatabaseContract, error) {
	pk, err := inventoryColumns(in)
	if err != nil {
		return DatabaseContract{}, err
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 120 || len(in.Rows) == 0 || len(in.Rows) > 10000 || len(in.Consumers) == 0 || len(in.Consumers) > 100 || in.WindowSeconds < 1 || in.WindowSeconds > 2592000 {
		return DatabaseContract{}, ErrInvalid
	}
	slices.SortFunc(in.Rows, func(a, b LegacyRow) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	for n, v := range in.Rows {
		if v.Key == 0 || n > 0 && in.Rows[n-1].Key == v.Key || v.Value != nil && len([]rune(*v.Value)) > 255 {
			return DatabaseContract{}, ErrInvalid
		}
	}
	return mutate(ctx, s, i, key, "database-contract-create", in, []string{"maintainer"}, func(tx *sql.Tx, _ Workspace) (DatabaseContract, error) {
		c := DatabaseContract{ID: hex.EncodeToString(randBytes(16)), Name: in.Name, Old: in.Old, New: in.New, Primary: pk, Metadata: in.Metadata, MigrationRepo: in.MigrationRepo, MigrationFile: in.MigrationFile, Rows: len(in.Rows), Backup: dbDigest(in.Rows), Revision: 1, WindowSeconds: in.WindowSeconds}
		var err error
		c.Consumers, c.MigrationSHA, err = databaseInventory(ctx, tx, i, in)
		if err != nil {
			return c, err
		}
		c.ASCII = in.ASCII
		c.Baseline = dbDigest([]any{c.Metadata, c.MigrationSHA, c.Consumers, c.Backup, c.Revision, c.ASCII})
		for _, stage := range []string{"expand", "dual_write", "backfill", "switch_reads", "retire_old_write"} {
			c.Packages = append(c.Packages, DatabasePackage{Stage: stage, Baseline: c.Baseline})
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return c, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO database_contracts(tenant,workspace,id,payload) VALUES(?,?,?,?)", i.Tenant, i.Workspace, c.ID, raw); err != nil {
			return c, err
		}
		statement, err := tx.PrepareContext(ctx, "INSERT INTO database_contract_backups VALUES(?,?,?,?,?)")
		if err != nil {
			return c, err
		}
		defer statement.Close()
		for _, row := range in.Rows {
			if _, err = statement.ExecContext(ctx, i.Tenant, i.Workspace, c.ID, row.Key, row.Value); err != nil {
				return c, err
			}
		}
		return c, audit(ctx, tx, i, "database-contract-create", c.ID, map[string]string{"baseline": c.Baseline, "backup": c.Backup})
	})
}
func databaseContract(ctx context.Context, db rowScanner, i Identity, id string) (DatabaseContract, error) {
	var c DatabaseContract
	if !dbID.MatchString(id) {
		return c, ErrMissing
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, "SELECT payload FROM database_contracts WHERE tenant=? AND workspace=? AND id=?", i.Tenant, i.Workspace, id).Scan(&raw); err != nil {
		return c, missing(err)
	}
	err := json.Unmarshal(raw, &c)
	return c, err
}
func (s *Store) DatabaseContract(ctx context.Context, i Identity, id string) (DatabaseContract, error) {
	return databaseContract(ctx, s.db, i, id)
}
func (s *Store) DatabaseContracts(ctx context.Context, i Identity) ([]DatabaseContract, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT payload FROM database_contracts WHERE tenant=? AND workspace=? ORDER BY id LIMIT 200", i.Tenant, i.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DatabaseContract{}
	for rows.Next() {
		var raw []byte
		var c DatabaseContract
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
