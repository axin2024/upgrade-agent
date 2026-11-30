package records

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/axin2024/upgrade-agent/internal/githubapp"
	"github.com/axin2024/upgrade-agent/internal/impact"
	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

type PlatformDelivery struct {
	Operation        string             `json:"operation_id"`
	Campaign         string             `json:"campaign_id"`
	Bundle           string             `json:"bundle_id"`
	Repository       string             `json:"repository_id"`
	Wave             string             `json:"wave_id"`
	Location         githubapp.Location `json:"repository"`
	BindingRevision  uint64             `json:"binding_revision"`
	Base             string             `json:"base_sha"`
	Branch           string             `json:"branch"`
	BundleSHA        string             `json:"bundle_hash"`
	ChangedPaths     []string           `json:"changed_paths"`
	State            string             `json:"state"`
	Problem          string             `json:"problem,omitempty"`
	Number           int64              `json:"pr_number,omitempty"`
	URL              string             `json:"pr_url,omitempty"`
	Draft            bool               `json:"draft"`
	Head             string             `json:"head_sha,omitempty"`
	InitialHead      string             `json:"initial_head_sha,omitempty"`
	Checks           []githubapp.Check  `json:"checks"`
	Merge            string             `json:"merge_sha,omitempty"`
	TargetTip        string             `json:"target_tip,omitempty"`
	Observed         string             `json:"verified_snapshot,omitempty"`
	Checked          time.Time          `json:"checked_at,omitzero"`
	CampaignRevision uint64             `json:"campaign_rev"`
}

type platformInputs struct {
	delivery     PlatformDelivery
	binding      PlatformBinding
	repo         EstateRepository
	bundle       CampaignBundle
	campaign     MigrationCampaign
	base, target snapshot.Snapshot
}

func readPlatformDelivery(ctx context.Context, db rowScanner, i Identity, campaign, bundle string) (PlatformDelivery, error) {
	var value PlatformDelivery
	var raw []byte
	if !digest.MatchString(campaign) || !digest.MatchString(bundle) {
		return value, ErrMissing
	}
	err := db.QueryRowContext(ctx, `SELECT payload FROM campaign_platform_deliveries WHERE tenant=? AND workspace=? AND campaign=? AND bundle=?`,
		i.Tenant, i.Workspace, campaign, bundle).Scan(&raw)
	if err != nil {
		return value, missing(err)
	}
	err = json.Unmarshal(raw, &value)
	return value, err
}

func savePlatformDelivery(ctx context.Context, tx *sql.Tx, i Identity, d PlatformDelivery) (PlatformDelivery, error) {
	d.Checked = time.Now().UTC()
	raw, err := json.Marshal(d)
	if err != nil {
		return d, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO campaign_platform_deliveries(tenant,workspace,campaign,bundle,payload)
		VALUES(?,?,?,?,?) ON DUPLICATE KEY UPDATE payload=?`, i.Tenant, i.Workspace, d.Campaign, d.Bundle, raw, raw)
	if err != nil {
		return d, err
	}
	return d, audit(ctx, tx, i, "campaign-platform-delivery", d.Campaign, d)
}

func loadPlatformInputs(ctx context.Context, tx *sql.Tx, i Identity, campaign, id string) (platformInputs, error) {
	var in platformInputs
	var err error
	in.bundle, err = readCampaignBundle(ctx, tx, i, campaign, id)
	if err != nil {
		return in, err
	}
	in.repo, err = estateRepository(ctx, tx, i, in.bundle.Repository)
	if err != nil {
		return in, err
	}
	if in.repo.PolicyRevision != in.bundle.Policy || len(in.repo.Policy.Export) == 0 {
		return in, ErrDenied
	}
	in.binding, err = readPlatformBinding(ctx, tx, i, in.repo.ID)
	if err != nil {
		return in, err
	}
	in.campaign, err = readCampaign(ctx, tx, i, campaign)
	if err != nil {
		return in, err
	}
	in.delivery, err = readPlatformDelivery(ctx, tx, i, campaign, id)
	if err != nil && !errors.Is(err, ErrMissing) {
		return in, err
	}
	in.base, err = readEstateSource(ctx, tx, i, in.repo, in.bundle.Base)
	if err != nil {
		return in, err
	}
	in.target, err = readEstateSource(ctx, tx, i, in.repo, in.bundle.Target)
	return in, err
}

func validatePlatformBundle(ctx context.Context, tx *sql.Tx, i Identity, in platformInputs) error {
	bundle, c := in.bundle, in.campaign
	change, ok := campaignChange(c, bundle.Wave, bundle.Repository)
	if bundle.State != "ready" || bundle.Digest != bundleDigest(bundle) || in.repo.Snapshot != bundle.Base ||
		c.ActiveWave >= len(c.Waves) || bundle.Wave != c.Waves[c.ActiveWave].ID || !ok || change != bundle.WaveChange {
		return ErrConflict
	}
	if err := verifyWaveAuthorization(ctx, tx, i, c, bundle.Wave); err != nil {
		return err
	}
	if err := checkCompatibilityWindow(ctx, tx, c, bundle.Wave); err != nil {
		return err
	}
	item, _, err := readCampaignCandidate(ctx, tx, i, c.ID, bundle.Candidate)
	if err != nil {
		return err
	}
	if item.Revision != bundle.CandidateRevision || item.State != "ready" {
		return errWaveIncomplete
	}
	rehearsal, err := readRehearsal(ctx, tx, i, c.ID, bundle.Rehearsal)
	if err != nil {
		return err
	}
	if rehearsal.State != "passed" || rehearsal.Matrix != matrixDigest(planMatrix(c, bundle.Wave)) {
		return errWaveIncomplete
	}
	return nil
}

func platformPlan(ctx context.Context, tx *sql.Tx, i Identity, in platformInputs) (PlatformDelivery, error) {
	base := in.base.Commit
	var prior string
	err := tx.QueryRowContext(ctx, `SELECT adoption_ref FROM campaign_bundles WHERE tenant=? AND workspace=? AND repository=?
		AND adoption_ref IS NOT NULL AND JSON_UNQUOTE(JSON_EXTRACT(payload,'$.target_snapshot'))=?
		ORDER BY id LIMIT 1`, i.Tenant, i.Workspace, in.repo.ID, in.bundle.Base).Scan(&prior)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PlatformDelivery{}, err
	}
	if prior != "" {
		base = prior
	}
	if !githubapp.ValidOID(base) || !slices.Equal(in.base.Roots, in.target.Roots) {
		return PlatformDelivery{}, ErrConflict
	}
	paths := []string{}
	for _, old := range in.base.Files {
		file, found := in.target.Find(old.Path)
		if !found || file.SHA256 != old.SHA256 {
			paths = append(paths, old.Path)
		}
	}
	for _, file := range in.target.Files {
		if _, found := in.base.Find(file.Path); !found {
			paths = append(paths, file.Path)
		}
	}
	slices.Sort(paths)
	if len(paths) == 0 || slices.ContainsFunc(paths, func(path string) bool { return !snapshot.Within(path, in.repo.Policy.Export) }) {
		return PlatformDelivery{}, ErrConflict
	}
	token := snapshot.Digest([]byte(strings.Join([]string{i.Tenant, i.Workspace, in.campaign.ID, in.bundle.ID, in.bundle.Digest,
		strconv.FormatUint(in.binding.Revision, 10), base, in.binding.Base}, "\x00")))
	return PlatformDelivery{Operation: token, Campaign: in.campaign.ID, Bundle: in.bundle.ID, Repository: in.repo.ID, Wave: in.bundle.Wave,
		Location: in.binding.Location, BindingRevision: in.binding.Revision, Base: base, Branch: "upgrade-agent/" + token,
		BundleSHA: in.bundle.Digest, ChangedPaths: paths, State: "preview", Checks: []githubapp.Check{}, CampaignRevision: in.campaign.Revision}, nil
}

func (p CampaignPlatform) Preview(ctx context.Context, i Identity, campaign, bundle string) (PlatformDelivery, error) {
	if !i.Can("maintainer") {
		return PlatformDelivery{}, ErrDenied
	}
	return transaction(ctx, p.Store, func(tx *sql.Tx) (PlatformDelivery, error) {
		in, err := loadPlatformInputs(ctx, tx, i, campaign, bundle)
		if err != nil {
			return in.delivery, err
		}
		if in.repo.Owner != i.Actor {
			return in.delivery, ErrDenied
		}
		if err := requirePlatformBinding(in.binding, in.repo); err != nil {
			return in.delivery, err
		}
		if in.delivery.Operation != "" {
			return in.delivery, nil
		}
		if err := validatePlatformBundle(ctx, tx, i, in); err != nil {
			return in.delivery, err
		}
		return platformPlan(ctx, tx, i, in)
	})
}

func (p CampaignPlatform) Delivery(ctx context.Context, i Identity, campaign, bundle string) (PlatformDelivery, error) {
	if !i.Can("maintainer", "reviewer", "verifier") {
		return PlatformDelivery{}, ErrDenied
	}
	return transaction(ctx, p.Store, func(tx *sql.Tx) (PlatformDelivery, error) {
		in, err := loadPlatformInputs(ctx, tx, i, campaign, bundle)
		if err != nil {
			return in.delivery, err
		}
		if in.delivery.Operation == "" {
			return in.delivery, ErrMissing
		}
		if requirePlatformBinding(in.binding, in.repo) != nil || in.binding.Revision != in.delivery.BindingRevision {
			in.delivery.State, in.delivery.Problem = "authorization_required", "repository binding changed"
		}
		return in.delivery, nil
	})
}

func (p CampaignPlatform) Draft(ctx context.Context, i Identity, campaign, bundle, operation string) (PlatformDelivery, error) {
	if !i.Can("maintainer") || !digest.MatchString(operation) {
		return PlatformDelivery{}, ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return transaction(ctx, p.Store, func(tx *sql.Tx) (PlatformDelivery, error) {
		if _, err := current(ctx, tx, i, true); err != nil {
			return PlatformDelivery{}, err
		}
		if err := checkGrant(ctx, tx, i); err != nil {
			return PlatformDelivery{}, err
		}
		in, err := loadPlatformInputs(ctx, tx, i, campaign, bundle)
		if err != nil {
			return in.delivery, err
		}
		if in.repo.Owner != i.Actor {
			return in.delivery, ErrDenied
		}
		if err := requirePlatformBinding(in.binding, in.repo); err != nil {
			return in.delivery, err
		}
		d, err := platformPlan(ctx, tx, i, in)
		if err != nil {
			return d, err
		}
		if in.delivery.Operation != "" {
			if in.delivery.Operation != d.Operation || in.delivery.Operation != operation {
				return d, ErrConflict
			}
			d = in.delivery
			if d.Number != 0 {
				return d, nil
			}
		} else if d.Operation != operation {
			return d, ErrConflict
		}
		if err := validatePlatformBundle(ctx, tx, i, in); err != nil {
			return d, err
		}
		if err := p.recheckPrior(ctx, tx, i, in.campaign); err != nil {
			d.State, d.Problem = "blocked_prior_delivery", "a previous platform delivery requires revalidation"
			return savePlatformDelivery(ctx, tx, i, d)
		}
		remote, err := p.connect(ctx, d.Location)
		if err != nil {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		pull, err := remote.FindPull(ctx, d.Branch)
		if err == nil {
			return savePlatformDelivery(ctx, tx, i, readPlatformPull(ctx, remote, in, d, pull))
		}
		if !errors.Is(err, githubapp.ErrMissing) {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		tip, err := remote.Tip(ctx, d.Location.Base)
		if err != nil {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		if tip != d.Base {
			d.State, d.Problem = "baseline_drifted", "target branch advanced; rehearse and approve a fresh bundle"
			d.TargetTip = tip
			return savePlatformDelivery(ctx, tx, i, d)
		}
		head, err := remote.CreateBranch(ctx, d.Branch, d.Base, d.BundleSHA, in.base, in.target, in.repo.Policy.Export)
		if err != nil {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		d.InitialHead = head
		pull, err = remote.CreateDraft(ctx, d.Branch, head, d.Base, d.BundleSHA)
		if err != nil && pull.Number == 0 {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		return savePlatformDelivery(ctx, tx, i, readPlatformPull(ctx, remote, in, d, pull))
	})
}

func platformFailure(d PlatformDelivery, err error) PlatformDelivery {
	d.Checks = []githubapp.Check{}
	switch {
	case errors.Is(err, githubapp.ErrDenied), errors.Is(err, githubapp.ErrMissing):
		d.State, d.Problem = "authorization_required", "repository, branch or permission requires revalidation"
	case errors.Is(err, githubapp.ErrConflict):
		d.State, d.Problem = "platform_conflict", "repository content or platform reference differs from the approved operation"
	default:
		d.State, d.Problem = "external_uncertain", "GitHub response incomplete; inspect the stable branch and retry"
	}
	return d
}

func readPlatformPull(ctx context.Context, remote PlatformRepository, in platformInputs, d PlatformDelivery, p githubapp.Pull) PlatformDelivery {
	d.Merge, d.TargetTip, d.Observed = "", "", ""
	d.Number, d.Head, d.Draft = p.Number, p.Head.SHA, p.Draft
	d.URL = "https://github.com/" + d.Location.Owner + "/" + d.Location.Name + "/pull/" + strconv.FormatInt(p.Number, 10)
	d.Checks, d.Problem = []githubapp.Check{}, ""
	if d.InitialHead == "" {
		d.InitialHead = d.Head
	}
	if !p.Merged && p.State != "open" {
		d.State, d.Problem = "closed", "PR closed before merge"
		return d
	}
	checks, err := remote.Checks(ctx, d.Head, in.binding.Required)
	if err != nil {
		return platformFailure(d, err)
	}
	current, err := remote.Pull(ctx, d.Number, d.Branch)
	if err != nil {
		return platformFailure(d, err)
	}
	if current.Head.SHA != d.Head || current.Merged != p.Merged || current.MergeSHA != p.MergeSHA || current.State != p.State || current.Draft != p.Draft {
		d.Head, d.Draft = current.Head.SHA, current.Draft
		d.State, d.Problem = "awaiting_ci", "PR changed during verification"
		return d
	}
	d.Checks = checks
	d.State = "awaiting_ci"
	if len(d.Checks) != len(in.binding.Required) || slices.ContainsFunc(d.Checks, func(it githubapp.Check) bool { return it.Head != d.Head || it.Result != "success" }) {
		if slices.ContainsFunc(d.Checks, func(it githubapp.Check) bool { return it.Result == "failed" }) {
			d.State = "ci_failed"
		}
		return d
	}
	if err := remote.VerifyHead(ctx, d.Base, d.Head, in.base, in.target, in.repo.Policy.Export); err != nil {
		if errors.Is(err, githubapp.ErrConflict) {
			d.State, d.Problem = "head_differs", "the current PR head does not match the approved contract content"
			return d
		}
		return platformFailure(d, err)
	}
	d.State = "ci_passed"
	if !p.Merged {
		return d
	}
	if p.MergedAt == nil || !githubapp.ValidOID(p.MergeSHA) {
		d.State, d.Problem = "merge_unverified", "GitHub has not returned the merge identity"
		return d
	}
	d.Merge = p.MergeSHA
	tip, err := remote.Tip(ctx, d.Location.Base)
	if err != nil {
		return platformFailure(d, err)
	}
	d.TargetTip = tip
	contains, err := remote.ContainsCommit(ctx, d.Merge, tip)
	if err != nil {
		return platformFailure(d, err)
	}
	if !contains {
		d.State, d.Problem = "merge_unverified", "target branch no longer contains the platform merge"
		return d
	}
	if err := remote.VerifyContent(ctx, d.Merge, in.target); err != nil {
		return platformFailure(d, err)
	}
	if in.bundle.State != "adopted" && tip != d.Merge {
		if err := remote.VerifyContent(ctx, tip, in.target); err != nil {
			return platformFailure(d, err)
		}
	}
	current, err = remote.Pull(ctx, d.Number, d.Branch)
	if err != nil {
		return platformFailure(d, err)
	}
	if current.Head.SHA != d.Head || !current.Merged || current.MergeSHA != d.Merge {
		d.State, d.Problem = "merge_unverified", "PR changed during merge verification"
		return d
	}
	observed, err := in.target.WithCommit(d.Merge)
	if err != nil {
		return platformFailure(d, err)
	}
	d.Observed, d.State = observed.Digest, "merge_verified"
	if in.bundle.State == "adopted" {
		if in.bundle.AdoptionRef != d.Merge || in.bundle.Observed != d.Observed {
			d.State, d.Problem = "merge_unverified", "GitHub merge differs from recorded adoption"
		} else {
			d.State = "adopted"
		}
	}
	return d
}

func (p CampaignPlatform) Sync(ctx context.Context, i Identity, campaign, bundle string, adopt bool) (PlatformDelivery, error) {
	if !i.Can("maintainer", "reviewer", "verifier") || adopt && !i.Can("maintainer") {
		return PlatformDelivery{}, ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return transaction(ctx, p.Store, func(tx *sql.Tx) (PlatformDelivery, error) {
		if _, err := current(ctx, tx, i, true); err != nil {
			return PlatformDelivery{}, err
		}
		if err := checkGrant(ctx, tx, i); err != nil {
			return PlatformDelivery{}, err
		}
		in, err := loadPlatformInputs(ctx, tx, i, campaign, bundle)
		if err != nil {
			return in.delivery, err
		}
		d := in.delivery
		if d.Operation == "" {
			return d, ErrMissing
		}
		if adopt && in.repo.Owner != i.Actor {
			return d, ErrDenied
		}
		if requirePlatformBinding(in.binding, in.repo) != nil || in.binding.Revision != d.BindingRevision {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, githubapp.ErrDenied))
		}
		remote, err := p.connect(ctx, d.Location)
		if err != nil {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		var pull githubapp.Pull
		if d.Number == 0 {
			pull, err = remote.FindPull(ctx, d.Branch)
		} else {
			pull, err = remote.Pull(ctx, d.Number, d.Branch)
		}
		if err != nil {
			return savePlatformDelivery(ctx, tx, i, platformFailure(d, err))
		}
		d = readPlatformPull(ctx, remote, in, d, pull)
		if adopt && d.State == "merge_verified" {
			if err := validatePlatformBundle(ctx, tx, i, in); err != nil {
				return d, err
			}
			if err := p.recheckPrior(ctx, tx, i, in.campaign); err != nil {
				d.State, d.Problem = "blocked_prior_delivery", "a previous platform delivery requires revalidation"
				return savePlatformDelivery(ctx, tx, i, d)
			}
			observed, err := in.target.WithCommit(d.Merge)
			if err != nil {
				return d, err
			}
			contracts, err := impact.IndexContracts(observed)
			if err != nil {
				return d, err
			}
			var version string
			err = tx.QueryRowContext(ctx, `SELECT version_name FROM estate_snapshots WHERE tenant=? AND workspace=? AND repository=?
				AND digest=? AND policy_revision=?`, i.Tenant, i.Workspace, in.repo.ID, in.bundle.Target, in.repo.PolicyRevision).Scan(&version)
			if err != nil {
				return d, err
			}
			if _, err := saveEstateSnapshot(ctx, tx, i, in.repo, observed, contracts, version, true); err != nil {
				return d, err
			}
			adopted, err := adoptCampaignBundleTx(ctx, tx, i, campaign, bundle,
				CampaignAdoptionInput{Expected: in.campaign.Revision, Ref: d.Merge, Observed: observed.Digest}, true)
			if err != nil {
				return d, err
			}
			d.State, d.CampaignRevision = "adopted", adopted.CampaignRevision
		}
		return savePlatformDelivery(ctx, tx, i, d)
	})
}

func priorPlatformDeliveries(ctx context.Context, tx *sql.Tx, i Identity, c MigrationCampaign) ([]PlatformDelivery, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.payload FROM campaign_platform_deliveries p JOIN campaign_bundles b
		ON b.tenant=p.tenant AND b.workspace=p.workspace AND b.campaign=p.campaign AND b.id=p.bundle
		WHERE p.tenant=? AND p.workspace=? AND p.campaign=? AND b.adoption_ref IS NOT NULL`, i.Tenant, i.Workspace, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlatformDelivery{}
	for rows.Next() {
		var d PlatformDelivery
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func verifyPriorPlatformPolicy(ctx context.Context, tx *sql.Tx, i Identity, c MigrationCampaign) error {
	deliveries, err := priorPlatformDeliveries(ctx, tx, i, c)
	if err != nil {
		return err
	}
	for _, d := range deliveries {
		repo, err := estateRepository(ctx, tx, i, d.Repository)
		if err != nil {
			return err
		}
		binding, err := readPlatformBinding(ctx, tx, i, d.Repository)
		if err != nil {
			return err
		}
		if d.State != "adopted" || binding.Revision != d.BindingRevision || requirePlatformBinding(binding, repo) != nil {
			return fmt.Errorf("%w: previous delivery requires platform revalidation", ErrConflict)
		}
	}
	return nil
}

func (p CampaignPlatform) recheckPrior(ctx context.Context, tx *sql.Tx, i Identity, c MigrationCampaign) error {
	if err := verifyPriorPlatformPolicy(ctx, tx, i, c); err != nil {
		return err
	}
	deliveries, err := priorPlatformDeliveries(ctx, tx, i, c)
	if err != nil {
		return err
	}
	for _, d := range deliveries {
		remote, err := p.connect(ctx, d.Location)
		if err != nil {
			return err
		}
		pull, err := remote.Pull(ctx, d.Number, d.Branch)
		if err != nil {
			return err
		}
		if !pull.Merged || pull.MergeSHA != d.Merge || pull.Head.SHA != d.Head {
			return ErrConflict
		}
		tip, err := remote.Tip(ctx, d.Location.Base)
		if err != nil {
			return err
		}
		ok, err := remote.ContainsCommit(ctx, d.Merge, tip)
		if err != nil {
			return err
		}
		if !ok {
			return ErrConflict
		}
	}
	return nil
}
