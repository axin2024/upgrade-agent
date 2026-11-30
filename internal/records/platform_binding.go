package records

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/axin2024/upgrade-agent/internal/githubapp"
	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

type PlatformRepository interface {
	Tip(context.Context, string) (string, error)
	CreateBranch(context.Context, string, string, string, snapshot.Snapshot, snapshot.Snapshot, []string) (string, error)
	CreateDraft(context.Context, string, string, string, string) (githubapp.Pull, error)
	FindPull(context.Context, string) (githubapp.Pull, error)
	Pull(context.Context, int64, string) (githubapp.Pull, error)
	Checks(context.Context, string, []githubapp.CheckRequirement) ([]githubapp.Check, error)
	VerifyHead(context.Context, string, string, snapshot.Snapshot, snapshot.Snapshot, []string) error
	VerifyContent(context.Context, string, snapshot.Snapshot) error
	ContainsCommit(context.Context, string, string) (bool, error)
}

type CampaignPlatform struct {
	Store   *Store
	Connect func(context.Context, githubapp.Location) (PlatformRepository, error)
}

func (p CampaignPlatform) connect(ctx context.Context, location githubapp.Location) (PlatformRepository, error) {
	if p.Connect == nil {
		return nil, githubapp.ErrDenied
	}
	return p.Connect(ctx, location)
}

type PlatformBindingInput struct {
	githubapp.Location
	Expected uint64                       `json:"expected_revision"`
	Required []githubapp.CheckRequirement `json:"required_checks"`
}

type PlatformBinding struct {
	githubapp.Location
	Repository string                       `json:"repository_id"`
	Revision   uint64                       `json:"revision"`
	Policy     uint64                       `json:"policy_revision"`
	Required   []githubapp.CheckRequirement `json:"required_checks"`
	State      string                       `json:"state"`
	Validated  time.Time                    `json:"validated_at,omitzero"`
}

func readPlatformBinding(ctx context.Context, db rowScanner, i Identity, repository string) (PlatformBinding, error) {
	return readJSON[PlatformBinding](ctx, db, i, repository, `SELECT payload FROM campaign_platform_bindings
		WHERE tenant=? AND workspace=? AND repository=?`)
}

func (p CampaignPlatform) Binding(ctx context.Context, i Identity, repository string) (PlatformBinding, error) {
	if !i.Can("maintainer", "reviewer", "verifier") {
		return PlatformBinding{}, ErrDenied
	}
	if _, err := estateRepository(ctx, p.Store.db, i, repository); err != nil {
		return PlatformBinding{}, err
	}
	return readPlatformBinding(ctx, p.Store.db, i, repository)
}

func expectedGitHubOrigin(repo EstateRepository, location githubapp.Location) bool {
	u, err := url.Parse(repo.Origin)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") &&
		strings.EqualFold(strings.TrimSuffix(u.Path, ".git"), "/"+location.Owner+"/"+location.Name)
}

func validPlatformChecks(checks []githubapp.CheckRequirement) bool {
	if len(checks) == 0 || len(checks) > 16 {
		return false
	}
	names := map[string]bool{}
	for _, check := range checks {
		if check.Name == "" || len(check.Name) > 160 || strings.TrimSpace(check.Name) != check.Name ||
			strings.ContainsAny(check.Name, "\r\n\x00") || (check.Kind != "check" && check.Kind != "status") ||
			check.AppID < 0 || (check.Kind == "status" && check.AppID != 0) || names[check.Kind+"\x00"+check.Name] {
			return false
		}
		names[check.Kind+"\x00"+check.Name] = true
	}
	return true
}

func (p CampaignPlatform) Bind(ctx context.Context, i Identity, key, repository string, in PlatformBindingInput) (PlatformBinding, error) {
	if !in.Location.Valid() || !validPlatformChecks(in.Required) {
		return PlatformBinding{}, ErrInvalid
	}
	if err := p.Store.VerifyCampaignOwner(ctx, i, repository); err != nil {
		return PlatformBinding{}, err
	}
	req := struct {
		Repository string
		PlatformBindingInput
	}{repository, in}
	return mutate(ctx, p.Store, i, key, "bind-campaign-platform", req, []string{"maintainer"}, func(tx *sql.Tx, _ Workspace) (PlatformBinding, error) {
		repo, err := estateRepository(ctx, tx, i, repository)
		if err != nil {
			return PlatformBinding{}, err
		}
		if repo.Owner != i.Actor || !expectedGitHubOrigin(repo, in.Location) || repo.PolicyRevision == 0 || len(repo.Policy.Export) == 0 {
			return PlatformBinding{}, ErrDenied
		}
		prior, err := readPlatformBinding(ctx, tx, i, repository)
		if err != nil && !errors.Is(err, ErrMissing) {
			return prior, err
		}
		if prior.Revision != in.Expected {
			return prior, ErrConflict
		}
		next := PlatformBinding{Location: in.Location, Repository: repository, Revision: prior.Revision + 1,
			Policy: repo.PolicyRevision, Required: in.Required, State: "unavailable"}
		if prior.State != "revoked" && prior.Location == in.Location && prior.Policy == repo.PolicyRevision && slices.Equal(prior.Required, in.Required) {
			next.Revision = prior.Revision
		}
		remote, err := p.connect(ctx, next.Location)
		if err == nil {
			var tip string
			tip, err = remote.Tip(ctx, next.Base)
			if err == nil {
				_, err = remote.Checks(ctx, tip, next.Required)
			}
		}
		if err == nil {
			next.State, next.Validated = "active", time.Now().UTC()
		}
		return next, savePlatformBinding(ctx, tx, i, next)
	}, func(tx *sql.Tx, binding PlatformBinding) error {
		repo, err := estateRepository(ctx, tx, i, repository)
		if err != nil {
			return err
		}
		current, err := readPlatformBinding(ctx, tx, i, repository)
		if err != nil || repo.Owner != i.Actor || current.Revision != binding.Revision {
			return ErrConflict
		}
		return nil
	})
}

func savePlatformBinding(ctx context.Context, tx *sql.Tx, i Identity, binding PlatformBinding) error {
	raw, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO campaign_platform_bindings(tenant,workspace,repository,payload)
		VALUES(?,?,?,?) ON DUPLICATE KEY UPDATE payload=?`, i.Tenant, i.Workspace, binding.Repository, raw, raw)
	if err != nil {
		return err
	}
	return audit(ctx, tx, i, "campaign-platform-binding", binding.Repository, binding)
}

func (p CampaignPlatform) Revoke(ctx context.Context, i Identity, key, repository string, expected uint64) (PlatformBinding, error) {
	req := struct {
		Repository string
		Revision   uint64
	}{repository, expected}
	return mutate(ctx, p.Store, i, key, "revoke-campaign-platform", req, []string{"maintainer"}, func(tx *sql.Tx, _ Workspace) (PlatformBinding, error) {
		repo, err := estateRepository(ctx, tx, i, repository)
		if err != nil {
			return PlatformBinding{}, err
		}
		if repo.Owner != i.Actor {
			return PlatformBinding{}, ErrDenied
		}
		binding, err := readPlatformBinding(ctx, tx, i, repository)
		if err != nil {
			return binding, err
		}
		if binding.Revision != expected {
			return binding, ErrConflict
		}
		binding.Revision++
		binding.State = "revoked"
		return binding, savePlatformBinding(ctx, tx, i, binding)
	}, func(tx *sql.Tx, _ PlatformBinding) error {
		repo, err := estateRepository(ctx, tx, i, repository)
		if err != nil {
			return err
		}
		if repo.Owner != i.Actor {
			return ErrDenied
		}
		return nil
	})
}

func requirePlatformBinding(binding PlatformBinding, repo EstateRepository) error {
	if binding.State != "active" || repo.PolicyRevision != binding.Policy ||
		len(repo.Policy.Export) == 0 || !expectedGitHubOrigin(repo, binding.Location) {
		return fmt.Errorf("%w: repository GitHub authorization must be revalidated", ErrDenied)
	}
	return nil
}
