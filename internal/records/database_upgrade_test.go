package records

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

// Compiles at the V4 release as well as V5. The candidate snapshot is still
// staged at backup time. Both restored paths must accept the same earlier commit.
func TestMySQLDatabaseUpgrade(t *testing.T) {
	mode := os.Getenv("UPGRADE_DB_ARCHIVE_MODE")
	if mode == "" {
		t.Skip("set UPGRADE_DB_ARCHIVE_MODE and UPGRADE_DB_ARCHIVE_FIXTURE")
	}
	dsn := os.Getenv("UPGRADE_DATABASE_TEST_DSN")
	ctx := t.Context()
	must(t, Migrate(dsn, 0))
	s, err := Open(ctx, dsn)
	must(t, err)
	defer s.Close()
	type archived struct {
		Grant string
		Repo  EstateRepository
		Next  snapshot.Snapshot
	}
	var v archived
	file := os.Getenv("UPGRADE_DB_ARCHIVE_FIXTURE")
	if mode == "seed" {
		g, e := s.Provision(ctx, "legacy", "db", "old-owner", "maintainer", time.Hour)
		must(t, e)
		v.Grant = g.Token
		i, e := s.Identify(ctx, g.Token)
		must(t, e)
		v.Repo, e = s.RegisterEstateRepository(ctx, i, "legacy-register", EstateRegistration{Package: "org/legacy", Origin: "https://example.invalid/old", Version: "old"})
		must(t, e)
		v.Repo, e = s.SetEstatePolicy(ctx, i, "legacy-policy", v.Repo.ID, EstatePolicyInput{Expected: v.Repo.Revision, EstatePolicy: EstatePolicy{Index: []string{"src"}}})
		must(t, e)
		base := captureEstateFixture(t, strings.Repeat("a", 40), []string{"src"}, map[string]string{"src/main.php": "<?php return 'legacy';"})
		v.Repo, e = s.PinEstateSnapshot(ctx, i, "legacy-pin", v.Repo.ID, EstateSnapshotInput{Expected: v.Repo.Revision, Version: "old", Snapshot: base})
		must(t, e)
		v.Next = captureEstateFixture(t, strings.Repeat("b", 40), []string{"src"}, map[string]string{"src/main.php": "<?php return 'next';"})
		_, e = s.PinEstateSnapshot(ctx, i, "legacy-stage", v.Repo.ID, EstateSnapshotInput{Expected: v.Repo.Revision, Version: "next", Snapshot: v.Next, Stage: true})
		must(t, e)
		raw, e := json.Marshal(v)
		must(t, e)
		must(t, os.WriteFile(file, raw, 0600))
		t.Logf("V4 pending %s at %s; staged %s", v.Repo.ID, v.Repo.SourceRef, v.Next.Digest)
		return
	}
	raw, err := os.ReadFile(file)
	must(t, err)
	must(t, json.Unmarshal(raw, &v))
	i, err := s.Identify(ctx, v.Grant)
	must(t, err)
	if i.Role != "maintainer" || i.Actor != "old-owner" {
		t.Fatal(i)
	}
	current := estateForTest(t, s, i, v.Repo.ID)
	if current.Snapshot != v.Repo.Snapshot || current.SourceRef != v.Repo.SourceRef {
		t.Fatal("legacy snapshot changed")
	}
	staged, err := readEstateSource(ctx, s.db, i, current, v.Next.Digest)
	must(t, err)
	input := EstateSnapshotInput{Expected: current.Revision, Version: "next", Snapshot: staged}
	r, err := s.PinEstateSnapshot(ctx, i, "resume-old-stage", current.ID, input)
	must(t, err)
	again, err := s.PinEstateSnapshot(ctx, i, "resume-old-stage", current.ID, input)
	must(t, err)
	if again.Revision != current.Revision+1 || r.Snapshot != v.Next.Digest || again.Snapshot != r.Snapshot {
		t.Fatal("lost or duplicated acceptance")
	}
	t.Logf("same legacy owner accepted captured commit %s once, sha256 %s r%d", r.SourceRef, r.Snapshot, r.Revision)
}
