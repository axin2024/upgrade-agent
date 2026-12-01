package records

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type DatabaseChange struct {
	Key        uint64 `json:"key,omitempty"`
	Owner      string `json:"owner,omitempty"`
	Revision   uint64 `json:"revision"`
	Baseline   string `json:"baseline"`
	Stage      string `json:"stage,omitempty"`
	Repository string `json:"repository,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Mode       string `json:"read_mode,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
	Limit      int    `json:"batch_size,omitempty"`
}
type DatabaseClientWrite struct {
	Key    uint64  `json:"key"`
	Value  *string `json:"value"`
	Client string  `json:"client"`
}

func targetType(ascii bool) string {
	if ascii {
		return " VARCHAR(255) CHARACTER SET ascii NULL"
	}
	return " VARCHAR(255) NULL"
}
func approvedDatabaseStage(c DatabaseContract, stage string) bool {
	for _, p := range c.Packages {
		if p.Stage == stage {
			return p.ApprovedBy != "" && p.Baseline == c.Baseline
		}
	}
	return false
}
func databaseBlockers(c DatabaseContract, now time.Time) []string {
	var blocked []string
	for _, v := range c.Consumers {
		reason := ""
		switch {
		case v.Dynamic && v.Claim == "":
			reason = "unclaimed dynamic reader"
		case v.Mode != "new":
			reason = "old or unobserved reader"
		case v.Since.IsZero() || now.Before(v.Since.Add(time.Duration(c.WindowSeconds)*time.Second)):
			reason = "observation window open"
		}
		if reason != "" {
			blocked = append(blocked, fmt.Sprintf("%s @ %s: %s", v.Repository, v.Commit, reason))
		}
	}
	return blocked
}
func databaseStage(c *DatabaseContract, i Identity, stage string) error {
	for n := range c.Packages {
		p := &c.Packages[n]
		if p.Stage != stage {
			continue
		}
		if n > 0 && !approvedDatabaseStage(*c, c.Packages[n-1].Stage) {
			return fmt.Errorf("%w: approve %s first", ErrConflict, c.Packages[n-1].Stage)
		}
		if stage == "dual_write" && !c.Expanded || stage == "backfill" && !c.DualReady {
			return fmt.Errorf("%w: prepare the approved rehearsal stage first", ErrConflict)
		}
		if stage == "switch_reads" && (!c.Complete || c.Comparison == "" || len(c.Exceptions) > 0) {
			return fmt.Errorf("%w: incomplete backfill or unresolved differences", ErrConflict)
		}
		if stage == "retire_old_write" {
			if reasons := databaseBlockers(*c, time.Now().UTC()); len(reasons) > 0 {
				return fmt.Errorf("%w: %s", ErrConflict, strings.Join(reasons, ", "))
			}
		}
		p.ApprovedBy = i.Actor
		p.Baseline = c.Baseline
		return nil
	}
	return ErrInvalid
}
func saveDatabaseContract(ctx context.Context, tx *sql.Tx, i Identity, c DatabaseContract, action string) (DatabaseContract, error) {
	c.Revision++
	raw, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE database_contracts SET payload=? WHERE tenant=? AND workspace=? AND id=?", raw, i.Tenant, i.Workspace, c.ID)
	if err != nil {
		return c, err
	}
	return c, audit(ctx, tx, i, "database-"+action, c.ID, map[string]any{"revision": c.Revision, "baseline": c.Baseline, "watermark": c.Watermark, "comparison": c.Comparison})
}

// MySQL DDL commits implicitly. Each step is idempotent and confined to a
// server-generated rehearsal table. The separate receipts transaction can be retried.
func (s *Store) prepareDatabaseClone(ctx context.Context, i Identity, c DatabaseContract) error {
	if !i.Can("maintainer") || !approvedDatabaseStage(c, "expand") {
		return ErrDenied
	}
	table := contractTable(c.ID)
	pk, old, next := dbQuote(c.Primary), dbQuote(c.Old), dbQuote(c.New)
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var locked int
	lock := "ua_db_" + c.ID
	if err = conn.QueryRowContext(ctx, "SELECT GET_LOCK(?,5)", lock).Scan(&locked); err != nil {
		return err
	}
	if locked != 1 {
		return ErrConflict
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), "SELECT RELEASE_LOCK(?)", lock)
	if _, err = conn.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+table+" ("+pk+" BIGINT UNSIGNED PRIMARY KEY,"+old+" VARCHAR(255) NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"); err != nil {
		return err
	}
	var added bool
	if err = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME=?)", "ua_rehearsal_"+c.ID, c.New).Scan(&added); err != nil {
		return err
	}
	if !added {
		if _, err = conn.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+next+targetType(c.ASCII)); err != nil {
			return err
		}
	}
	if _, err = conn.ExecContext(ctx, "INSERT INTO "+table+" ("+pk+","+old+") SELECT b.row_id,b.original_value FROM database_contract_backups b LEFT JOIN "+table+" d ON d."+pk+"=b.row_id WHERE b.tenant=? AND b.workspace=? AND b.contract_id=? AND d."+pk+" IS NULL", i.Tenant, i.Workspace, c.ID); err != nil {
		return err
	}
	if !approvedDatabaseStage(c, "dual_write") {
		return nil
	}
	// Independent old and new clients can use ordinary SQL against this isolated clone.
	insert := " IF NEW." + old + " IS NULL THEN SET NEW." + old + "=NEW." + next + "; ELSEIF NEW." + next + " IS NULL THEN SET NEW." + next + "=NEW." + old + "; ELSEIF NOT (BINARY NEW." + old + " <=> BINARY NEW." + next + ") THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='inconsistent contract write'; END IF;"
	update := " IF NOT(BINARY NEW." + old + " <=> BINARY OLD." + old + ") AND NOT(BINARY NEW." + next + " <=> BINARY OLD." + next + ") AND NOT(BINARY NEW." + old + " <=> BINARY NEW." + next + ") THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='conflicting contract write'; ELSEIF NOT(BINARY NEW." + old + " <=> BINARY OLD." + old + ") THEN SET NEW." + next + "=NEW." + old + "; ELSEIF NOT(BINARY NEW." + next + " <=> BINARY OLD." + next + ") THEN SET NEW." + old + "=NEW." + next + "; END IF;"
	for _, event := range []struct{ name, body string }{{"INSERT", insert}, {"UPDATE", update}} {
		name := dbQuote("ua_" + strings.ToLower(event.name) + "_" + c.ID)
		if _, err = conn.ExecContext(ctx, "CREATE TRIGGER IF NOT EXISTS "+name+" BEFORE "+event.name+" ON "+table+" FOR EACH ROW BEGIN "+event.body+" END"); err != nil {
			return err
		}
	}
	return nil
}
func (c DatabaseContract) dataCols() (string, string, string, string) {
	return contractTable(c.ID), dbQuote(c.Primary), dbQuote(c.Old), dbQuote(c.New)
}

func databaseBatch(ctx context.Context, tx *sql.Tx, c *DatabaseContract, limit int) error {
	if !approvedDatabaseStage(*c, "backfill") || limit < 1 || limit > 500 {
		return ErrInvalid
	}
	tbl, pk, old, next := c.dataCols()
	rows, err := tx.QueryContext(ctx, "SELECT "+pk+" FROM "+tbl+" WHERE "+pk+">? ORDER BY "+pk+" LIMIT ? FOR UPDATE", c.Watermark, limit)
	if err != nil {
		return err
	}
	var keys []uint64
	for rows.Next() {
		var k uint64
		if err = rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(keys) > 0 {
		b := DatabaseBatch{First: keys[0], Last: keys[len(keys)-1]}
		safe := ""
		if c.ASCII {
			safe = " AND OCTET_LENGTH(" + old + ")=CHAR_LENGTH(" + old + ")"
		}
		res, err := tx.ExecContext(ctx, "UPDATE "+tbl+" SET "+next+"="+old+" WHERE "+pk+" BETWEEN ? AND ? AND "+next+" IS NULL AND "+old+" IS NOT NULL"+safe, b.First, b.Last)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		b.Updated = int(n)
		b.Skipped = len(keys) - b.Updated
		c.Batches = append(c.Batches, b)
		c.Watermark = b.Last
	}
	err = tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM "+tbl+" WHERE "+pk+">?)", c.Watermark).Scan(&c.Complete)
	c.Comparison = ""
	return err
}
func databaseCompare(ctx context.Context, tx *sql.Tx, c *DatabaseContract, owner string) error {
	tbl, pk, old, next := c.dataCols()
	rows, err := tx.QueryContext(ctx, "SELECT "+pk+","+old+","+next+" FROM "+tbl+" ORDER BY "+pk+" FOR UPDATE")
	if err != nil {
		return err
	}
	defer rows.Close()
	previous := map[uint64]string{}
	for _, d := range c.Exceptions {
		previous[d.Key] = d.Owner
	}
	c.Exceptions = []DatabaseException{}
	type tuple struct {
		ID       uint64
		Old, New *string
	}
	var values []tuple
	for rows.Next() {
		var v tuple
		if err = rows.Scan(&v.ID, &v.Old, &v.New); err != nil {
			return err
		}
		values = append(values, v)
		if v.Old == nil && v.New == nil || v.Old != nil && v.New != nil && *v.Old == *v.New {
			continue
		}
		reason := "value_mismatch"
		if v.Old == nil || v.New == nil {
			reason = "null_mismatch"
		}
		if c.ASCII && v.Old != nil && strings.IndexFunc(*v.Old, func(r rune) bool { return r > 127 }) >= 0 {
			reason = "conversion_failure"
		}
		name := previous[v.ID]
		if name == "" {
			name = owner
		}
		c.Exceptions = append(c.Exceptions, DatabaseException{Key: v.ID, Reason: reason, Owner: name})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	c.Comparison = dbDigest(values)
	return nil
}
func databaseObservation(ctx context.Context, tx *sql.Tx, i Identity, c *DatabaseContract, in DatabaseChange, claim bool) error {
	for n := range c.Consumers {
		v := &c.Consumers[n]
		if v.Repository != in.Repository {
			continue
		}
		repo, err := estateRepository(ctx, tx, i, v.Repository)
		if err != nil {
			return err
		}
		if repo.Owner != i.Actor && i.Role != "admin" {
			return ErrDenied
		}
		if strings.TrimSpace(in.Evidence) == "" || len(in.Evidence) > 700 {
			return ErrInvalid
		}
		if claim {
			v.Claim = in.Evidence
			return nil
		}
		if !approvedDatabaseStage(*c, "switch_reads") || in.Mode != "new" && in.Mode != "old" || v.Dynamic && v.Claim == "" {
			return ErrConflict
		}
		current, err := readEstateSource(ctx, tx, i, repo, repo.Snapshot)
		if err != nil {
			return err
		}
		if !adoptionRef.MatchString(in.Commit) || in.Commit != current.Commit {
			return fmt.Errorf("%w: current accepted repository commit differs", ErrConflict)
		}
		table, pk, col, newCol := c.dataCols()
		if in.Mode == "new" {
			col = newCol
		}
		query := "SELECT " + pk + "," + col + " FROM " + table
		var args []any
		if in.Key != 0 {
			query += " WHERE " + pk + "=?"
			args = append(args, in.Key)
		}
		var value *string
		if err = tx.QueryRowContext(ctx, query+" ORDER BY "+pk+" LIMIT 1", args...).Scan(&v.ReadKey, &value); err != nil {
			return missing(err)
		}
		v.ReadDigest = dbDigest(value)
		if v.Mode != in.Mode || v.Version != in.Commit || v.Since.IsZero() {
			v.Since = time.Now().UTC()
		}
		v.Mode, v.Version, v.Evidence = in.Mode, in.Commit, in.Evidence
		return nil
	}
	return ErrMissing
}
func (s *Store) ChangeDatabaseContract(ctx context.Context, i Identity, key, id, action string, in DatabaseChange) (DatabaseContract, error) {
	// Reserve capacity before the workspace transaction. DDL requires its own
	// connection because MySQL implicitly commits the connection executing it.
	if action == "prepare" {
		if !i.Can("maintainer") {
			return DatabaseContract{}, ErrDenied
		}
		select {
		case s.ddlSlots <- struct{}{}:
			defer func() { <-s.ddlSlots }()
		case <-ctx.Done():
			return DatabaseContract{}, ctx.Err()
		}
	}
	roles := []string{"maintainer"}
	if action == "compare" || action == "observe" || action == "claim" {
		roles = append(roles, "reviewer", "verifier")
	}
	request := struct {
		ID string
		DatabaseChange
	}{id, in}
	return mutate(ctx, s, i, key, "database-"+action, request, roles, func(tx *sql.Tx, _ Workspace) (DatabaseContract, error) {
		c, err := databaseContract(ctx, tx, i, id)
		if err != nil {
			return c, err
		}
		if c.Revision != in.Revision || c.Baseline != in.Baseline {
			return c, ErrConflict
		}
		if c.Cleanup != "" && action != "compare" {
			return c, ErrConflict
		}
		switch action {
		case "prepare":
			err = s.prepareDatabaseClone(ctx, i, c)
			if err == nil {
				c.Expanded = true
				c.DualReady = approvedDatabaseStage(c, "dual_write")
			}
		case "approve":
			if in.Stage == "retire_old_write" {
				if reasons := databaseBlockers(c, time.Now().UTC()); len(reasons) > 0 {
					return c, fmt.Errorf("%w: %s", ErrConflict, strings.Join(reasons, ", "))
				}
			}
			if in.Stage == "switch_reads" || in.Stage == "retire_old_write" {
				if !c.DualReady || !c.Complete {
					return c, fmt.Errorf("%w: complete the approved backfill before switching consumers", ErrConflict)
				}
				if err = databaseCompare(ctx, tx, &c, i.Actor); err != nil {
					return c, err
				}
				if len(c.Exceptions) > 0 {
					return c, fmt.Errorf("%w: %d database differences", ErrConflict, len(c.Exceptions))
				}
			}
			if err = databaseStage(&c, i, in.Stage); err != nil {
				return c, err
			}
			if in.Stage == "retire_old_write" {
				for _, v := range c.Consumers {
					repo, err := estateRepository(ctx, tx, i, v.Repository)
					if err != nil {
						return c, err
					}
					if repo.SourceRef != v.Version {
						return c, fmt.Errorf("%w: repository %s changed after observation", ErrConflict, v.Repository)
					}
				}
				c.Cleanup = "ALTER TABLE " + dbQuote(c.Metadata.Table) + " DROP COLUMN " + dbQuote(c.Old) + ";"
				c.Recovery = "Reintroduce " + dbQuote(c.Old) + " VARCHAR(255) NULL, copy " + dbQuote(c.New) + " by " + dbQuote(c.Primary) + ", verify both clients and the saved original backup " + c.Backup + "."
			}
		case "batch":
			err = databaseBatch(ctx, tx, &c, in.Limit)
		case "compare":
			if !c.Expanded {
				return c, fmt.Errorf("%w: prepare the expanded clone first", ErrConflict)
			}
			err = databaseCompare(ctx, tx, &c, i.Actor)
		case "claim", "observe":
			err = databaseObservation(ctx, tx, i, &c, in, action == "claim")
		case "assign":
			var exists bool
			err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM access_grants WHERE tenant=? AND workspace=? AND actor=? AND revoked IS NULL AND expires>UTC_TIMESTAMP(6))", i.Tenant, i.Workspace, in.Owner).Scan(&exists)
			if err != nil {
				return c, err
			}
			if !exists {
				return c, ErrMissing
			}
			n := slices.IndexFunc(c.Exceptions, func(e DatabaseException) bool { return e.Key == in.Key })
			if n < 0 {
				return c, ErrMissing
			}
			c.Exceptions[n].Owner = in.Owner
		case "rebase":
			if !c.Expanded {
				return c, fmt.Errorf("%w: prepare the clone before validating its watermark", ErrConflict)
			}
			if len(in.Evidence) == 0 || len(in.Evidence) > 700 {
				return c, ErrInvalid
			}
			repo, e := estateRepository(ctx, tx, i, c.MigrationRepo)
			if e != nil {
				return c, e
			}
			newConsumers, migration, e := databaseInventory(ctx, tx, i, DatabaseContractInput{ASCII: c.ASCII, Old: c.Old, New: c.New, Metadata: c.Metadata, MigrationRepo: c.MigrationRepo, MigrationFile: c.MigrationFile, Consumers: consumerIDs(c.Consumers)})
			if e != nil {
				return c, e
			}
			if err = databaseCompare(ctx, tx, &c, i.Actor); err != nil {
				return c, err
			}
			for _, d := range c.Exceptions {
				if d.Key <= c.Watermark {
					return c, fmt.Errorf("%w: verified prefix changed at %d", ErrConflict, d.Key)
				}
			}
			c.Baseline = dbDigest([]any{c.Baseline, repo.Snapshot, migration, newConsumers, in.Evidence, c.Watermark, c.Comparison})
			c.MigrationSHA, c.Consumers = migration, newConsumers
			c.Expanded = false
			c.DualReady = false
			for n := range c.Packages {
				c.Packages[n].ApprovedBy = ""
				c.Packages[n].Baseline = c.Baseline
			}
		default:
			return c, ErrInvalid
		}
		if err != nil {
			return c, err
		}
		return saveDatabaseContract(ctx, tx, i, c, action)
	})
}
func consumerIDs(consumers []DatabaseConsumer) []string {
	out := make([]string, 0, len(consumers))
	for _, c := range consumers {
		out = append(out, c.Repository)
	}
	return out
}
func (s *Store) DatabaseWrite(ctx context.Context, i Identity, key, id string, in DatabaseClientWrite) (LegacyRow, error) {
	if in.Key == 0 || !slices.Contains([]string{"old", "new"}, in.Client) || in.Value != nil && len([]rune(*in.Value)) > 255 {
		return LegacyRow{}, ErrInvalid
	}
	return mutate(ctx, s, i, key, "database-client-write", struct {
		ID string
		DatabaseClientWrite
	}{id, in}, []string{"maintainer", "verifier"}, func(tx *sql.Tx, _ Workspace) (LegacyRow, error) {
		c, err := databaseContract(ctx, tx, i, id)
		if err != nil {
			return LegacyRow{}, err
		}
		if !approvedDatabaseStage(c, "dual_write") || !c.DualReady || c.Cleanup != "" {
			return LegacyRow{}, ErrConflict
		}
		tbl, pk, old, next := c.dataCols()
		col := old
		opposite := next
		if in.Client == "new" {
			col, opposite = next, old
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO "+tbl+" ("+pk+","+col+") VALUES(?,?) AS incoming ON DUPLICATE KEY UPDATE "+col+"=incoming."+col, in.Key, in.Value)
		if err != nil {
			return LegacyRow{}, err
		}
		v := LegacyRow{Key: in.Key}
		err = tx.QueryRowContext(ctx, "SELECT "+opposite+" FROM "+tbl+" WHERE "+pk+"=?", in.Key).Scan(&v.Value)
		return v, err
	})
}
func (s *Store) DatabaseBackup(ctx context.Context, i Identity, id string) ([]LegacyRow, error) {
	if !i.Can("maintainer", "verifier") {
		return nil, ErrDenied
	}
	c, err := databaseContract(ctx, s.db, i, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT row_id,original_value FROM database_contract_backups WHERE tenant=? AND workspace=? AND contract_id=? ORDER BY row_id", i.Tenant, i.Workspace, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LegacyRow{}
	for rows.Next() {
		var row LegacyRow
		if err = rows.Scan(&row.Key, &row.Value); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if dbDigest(out) != c.Backup {
		return nil, errors.New("backup digest mismatch")
	}
	return out, nil
}
