package records

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

func TestMySQLDatabaseContract(t *testing.T) {
	dsn := os.Getenv("UPGRADE_DATABASE_TEST_DSN")
	if dsn == "" {
		t.Skip("set UPGRADE_DATABASE_TEST_DSN to an empty disposable schema")
	}
	ctx := t.Context()
	must(t, Migrate(dsn, 0))
	s, err := Open(ctx, dsn)
	must(t, err)
	defer func() { _ = s.Close() }()
	raw, err := sql.Open("mysql", dsn)
	must(t, err)
	defer raw.Close()
	_, err = raw.ExecContext(ctx, "CREATE TABLE example_customers (id BIGINT UNSIGNED PRIMARY KEY, label VARCHAR(255) NULL, KEY old_name(label))")
	must(t, err)
	meta, err := CaptureDatabaseMetadata(ctx, raw, "example_customers")
	must(t, err)
	if len(meta.Columns) != 2 || len(meta.Indexes) != 2 {
		t.Fatal("metadata incomplete")
	}
	calls := 0
	key := func() string { calls++; return fmt.Sprintf("database-test-%d", calls) }
	grant, err := s.Provision(ctx, "qa", "db", "database-owner", "maintainer", time.Hour)
	must(t, err)
	owner, err := s.Identify(ctx, grant.Token)
	must(t, err)
	vgrant, err := s.Provision(ctx, "qa", "db", "qa-review", "verifier", time.Hour)
	must(t, err)
	verify, err := s.Identify(ctx, vgrant.Token)
	must(t, err)
	outside := operator(t, ctx, s, "other", "db", "outside", "admin")
	type source struct {
		dir  string
		repo EstateRepository
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		command := exec.CommandContext(ctx, "git", args...)
		command.Dir = dir
		b, e := command.CombinedOutput()
		if e != nil {
			t.Fatalf("git: %v %s", e, b)
		}
		return strings.TrimSpace(string(b))
	}
	pushSnapshot := func(v *source, rev string) {
		t.Helper()
		git(v.dir, "add", "src")
		git(v.dir, "-c", "user.name=QA", "-c", "user.email=qa@example.invalid", "commit", "-m", rev)
		src, err := snapshot.Capture(v.dir, git(v.dir, "rev-parse", "HEAD"), []string{"src"})
		must(t, err)
		v.repo, err = s.PinEstateSnapshot(ctx, owner, key(), v.repo.ID, EstateSnapshotInput{Expected: v.repo.Revision, Version: rev, Snapshot: src})
		must(t, err)
	}
	var repos []source
	var ids []string
	for n, name := range []string{"billing", "search", "report"} {
		v := source{dir: t.TempDir()}
		git(v.dir, "init", "-b", "main")
		must(t, os.Mkdir(filepath.Join(v.dir, "src"), 0755))
		code := "SELECT label FROM example_customers"
		if n == 2 {
			code = "SELECT " + string('$') + "field FROM example_customers"
		}
		must(t, os.WriteFile(filepath.Join(v.dir, "src/read.sql"), []byte(code), 0600))
		if n == 0 {
			must(t, os.WriteFile(filepath.Join(v.dir, "src/expand.sql"), []byte("ALTER TABLE example_customers ADD COLUMN display_name VARCHAR(255) CHARACTER SET ascii NULL;"), 0600))
		}
		v.repo, err = s.RegisterEstateRepository(ctx, owner, key(), EstateRegistration{Package: "example/" + name, Origin: "https://example.invalid/" + name, Version: "old"})
		must(t, err)
		v.repo, err = s.SetEstatePolicy(ctx, owner, key(), v.repo.ID, EstatePolicyInput{Expected: v.repo.Revision, EstatePolicy: EstatePolicy{Index: []string{"src"}, Export: []string{"src"}}})
		must(t, err)
		pushSnapshot(&v, "legacy")
		repos = append(repos, v)
		ids = append(ids, v.repo.ID)
	}
	in := DatabaseContractInput{ASCII: true, Name: "Customer display name", Metadata: meta, Old: "label", New: "display_name", MigrationRepo: ids[0], MigrationFile: "src/expand.sql", Consumers: ids, WindowSeconds: 2}
	for n := 1; n <= 100; n++ {
		val := fmt.Sprintf("masked-%03d", n)
		if n == 90 {
			val = "待转换"
		}
		in.Rows = append(in.Rows, LegacyRow{uint64(n), &val})
	}
	c, err := s.CreateDatabaseContract(ctx, owner, key(), in)
	must(t, err)
	if c.Consumers[0].Dynamic || c.Consumers[1].Dynamic || !c.Consumers[2].Dynamic {
		t.Fatal(c.Consumers)
	}
	if _, e := s.DatabaseContract(ctx, outside, c.ID); !errors.Is(e, ErrMissing) {
		t.Fatal(e)
	}
	change := func(who Identity, action string, d DatabaseChange) error {
		d.Revision, d.Baseline = c.Revision, c.Baseline
		v, e := s.ChangeDatabaseContract(ctx, who, key(), c.ID, action, d)
		if e == nil {
			c = v
		}
		return e
	}
	approve := func(stage string) { t.Helper(); must(t, change(owner, "approve", DatabaseChange{Stage: stage})) }
	if e := change(owner, "approve", DatabaseChange{Stage: "retire_old_write"}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	must(t, change(owner, "claim", DatabaseChange{Repository: ids[2], Evidence: "runtime table router reviewed"}))
	t.Log("UPG5-01/02 three real Git repositories, two static files/lines, one dynamic reader; early deletion blocked")
	prepare := func() {
		t.Helper()
		approve("expand")
		must(t, change(owner, "prepare", DatabaseChange{}))
		approve("dual_write")
		must(t, change(owner, "prepare", DatabaseChange{}))
		approve("backfill")
	}
	prepare()
	table, pk, old, next := c.dataCols()
	for _, pair := range [][2]string{{old, next}, {next, old}} {
		value := "roundtrip-" + pair[0]
		_, e := raw.ExecContext(ctx, "UPDATE "+table+" SET "+pair[0]+"=? WHERE "+pk+"=9", value)
		must(t, e)
		var opposite string
		must(t, raw.QueryRowContext(ctx, "SELECT "+pair[1]+" FROM "+table+" WHERE "+pk+"=9").Scan(&opposite))
		if opposite != value {
			t.Fatal(opposite)
		}
	}
	batch := func() { t.Helper(); must(t, change(owner, "batch", DatabaseChange{Limit: 20})) }
	for n := 0; n < 3; n++ {
		batch()
	}
	if c.Watermark != 60 {
		t.Fatal(c.Watermark)
	}
	_, err = raw.ExecContext(ctx, "UPDATE "+table+" SET "+old+"='live-newest' WHERE "+pk+"=77")
	must(t, err)
	oldRev, oldBase := c.Revision, c.Baseline
	must(t, os.WriteFile(filepath.Join(repos[0].dir, "src/expand.sql"), []byte("ALTER TABLE example_customers\nADD COLUMN display_name VARCHAR(255) CHARACTER SET ascii NULL;"), 0600))
	pushSnapshot(&repos[0], "revised-expansion")
	must(t, s.Close())
	s, err = Open(ctx, dsn)
	must(t, err)
	c, err = s.DatabaseContract(ctx, owner, c.ID)
	must(t, err)
	must(t, change(owner, "rebase", DatabaseChange{Evidence: "checked out revised migration rehearsal"}))
	if c.Baseline == oldBase || c.Watermark != 60 || approvedDatabaseStage(c, "backfill") {
		t.Fatal("invalid rebase")
	}
	_, err = s.ChangeDatabaseContract(ctx, owner, key(), c.ID, "batch", DatabaseChange{Revision: oldRev, Baseline: oldBase, Limit: 20})
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	prepare()
	batch()
	batch()
	if !c.Complete || len(c.Batches) != 5 || c.Watermark != 100 {
		t.Fatal(c.Batches)
	}
	var latest string
	must(t, raw.QueryRowContext(ctx, "SELECT "+next+" FROM "+table+" WHERE "+pk+"=77").Scan(&latest))
	if latest != "live-newest" {
		t.Fatal(latest)
	}
	t.Log("UPG5-03/04/08 distinct old/new SQL clients saw each other's writes; after batch 3 closed/reopened store, confirmed watermark 60, superseded approval refused; all 100 covered, latest row 77 retained")
	// Inject a broken, externally written clone to exercise the discrepancy report.
	_, err = raw.ExecContext(ctx, "DROP TRIGGER "+dbQuote("ua_update_"+c.ID))
	must(t, err)
	_, err = raw.ExecContext(ctx, "UPDATE "+table+" SET "+next+"=NULL WHERE "+pk+" IN (2,6)")
	must(t, err)
	must(t, change(verify, "compare", DatabaseChange{}))
	if len(c.Exceptions) != 3 || c.Exceptions[0].Key != 2 || c.Exceptions[2].Key != 90 || c.Exceptions[2].Reason != "conversion_failure" {
		t.Fatal(c.Exceptions)
	}
	_, err = raw.ExecContext(ctx, "UPDATE "+table+" SET "+next+"="+old+" WHERE "+pk+" IN (2,6)")
	must(t, err)
	must(t, change(verify, "compare", DatabaseChange{}))
	if len(c.Exceptions) != 1 || c.Exceptions[0].Key != 90 {
		t.Fatal(c.Exceptions)
	}
	if e := change(owner, "approve", DatabaseChange{Stage: "switch_reads"}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	_, err = raw.ExecContext(ctx, "UPDATE "+table+" SET "+next+"='fixed-90',"+old+"='fixed-90' WHERE "+pk+"=90")
	must(t, err)
	must(t, change(owner, "prepare", DatabaseChange{}))
	must(t, change(verify, "compare", DatabaseChange{}))
	approve("switch_reads")
	must(t, change(owner, "claim", DatabaseChange{Repository: ids[2], Evidence: "owner verified dynamic report"}))
	for n := range repos {
		v := &repos[n]
		mode := "new"
		if n < 2 {
			must(t, os.WriteFile(filepath.Join(v.dir, "src/read.sql"), []byte("SELECT display_name FROM example_customers"), 0600))
			pushSnapshot(v, "switch-read")
		} else {
			mode = "old"
		}
		must(t, change(owner, "observe", DatabaseChange{Repository: v.repo.ID, Mode: mode, Commit: v.repo.SourceRef, Evidence: "read audit for " + v.repo.Package}))
	}
	if e := change(owner, "approve", DatabaseChange{Stage: "retire_old_write"}); !errors.Is(e, ErrConflict) || !strings.Contains(e.Error(), ids[2]) {
		t.Fatalf("missing reader %v", e)
	}
	v := &repos[2]
	must(t, os.WriteFile(filepath.Join(v.dir, "src/read.sql"), []byte("SELECT display_name FROM example_customers"), 0600))
	pushSnapshot(v, "runtime-switch")
	must(t, change(owner, "observe", DatabaseChange{Repository: v.repo.ID, Mode: "new", Commit: v.repo.SourceRef, Evidence: "observed new runtime field"}))
	if e := change(owner, "approve", DatabaseChange{Stage: "retire_old_write"}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(2100 * time.Millisecond):
	}
	approve("retire_old_write")
	if c.Cleanup == "" || c.Recovery == "" || c.Comparison == "" {
		t.Fatal("delivery incomplete")
	}
	rows, err := s.DatabaseBackup(ctx, verify, c.ID)
	must(t, err)

	legacy, err := raw.Conn(ctx)
	must(t, err)
	defer legacy.Close()
	_, err = legacy.ExecContext(ctx, "CREATE TEMPORARY TABLE restored_customers (id BIGINT PRIMARY KEY,label VARCHAR(255))")
	must(t, err)
	for _, row := range rows {
		_, err = legacy.ExecContext(ctx, "INSERT INTO restored_customers VALUES(?,?)", row.Key, row.Value)
		must(t, err)
	}
	var original string
	must(t, legacy.QueryRowContext(ctx, "SELECT label FROM restored_customers WHERE id=77").Scan(&original))
	if original != "masked-077" {
		t.Fatal(original)
	}
	t.Logf("UPG5-05/06/07 recoverable differences 3 -> 1 -> 0; all three current Git heads observed; approved cleanup, data hash %s; restored 100 original records", c.Comparison)
	if file := os.Getenv("UPGRADE_DATABASE_BROWSER_FIXTURE"); file != "" {
		body, e := json.Marshal(map[string]string{"owner": grant.Token, "verifier": vgrant.Token, "id": c.ID})
		must(t, e)
		must(t, os.WriteFile(file, body, 0600))
	}
}
