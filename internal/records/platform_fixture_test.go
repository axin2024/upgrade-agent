package records

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/axin2024/upgrade-agent/internal/githubapp"
	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

type platformFixture struct {
	tip, branch, head         string
	pull                      githubapp.Pull
	contents                  map[string]snapshot.Snapshot
	checks                    map[string]string
	parents                   map[string]string
	pullWrites, branchWrites  int
	denied, dropDraftResponse bool
}

func newPlatformFixture(base snapshot.Snapshot) *platformFixture {
	return &platformFixture{tip: base.Commit, contents: map[string]snapshot.Snapshot{base.Commit: base},
		checks: map[string]string{}, parents: map[string]string{}}
}

func (r *platformFixture) Tip(_ context.Context, branch string) (string, error) {
	switch branch {
	case "main":
		return r.tip, nil
	case r.branch:
		return r.head, nil
	default:
		return "", githubapp.ErrMissing
	}
}

func (r *platformFixture) CreateBranch(ctx context.Context, branch, base, _ string, before, after snapshot.Snapshot, _ []string) (string, error) {
	if base != r.tip || r.VerifyContent(ctx, base, before) != nil {
		return "", githubapp.ErrConflict
	}
	if r.branch == branch {
		return r.head, nil
	}
	r.branchWrites++
	r.branch = branch
	r.head = strings.Repeat("1", 40)
	r.contents[r.head], r.parents[r.head] = after, base
	return r.head, nil
}

func (r *platformFixture) CreateDraft(_ context.Context, branch, head, base, _ string) (githubapp.Pull, error) {
	if base != r.tip || head != r.head || branch != r.branch {
		return githubapp.Pull{}, githubapp.ErrConflict
	}
	r.pullWrites++
	r.pull = githubapp.Pull{Number: 1, Draft: true, State: "open", Head: githubapp.Ref{Name: branch, SHA: head}, Base: githubapp.Ref{Name: "main", SHA: base}}
	if r.dropDraftResponse {
		r.dropDraftResponse = false
		return githubapp.Pull{}, errors.New("fixture lost the draft write response")
	}
	return r.pull, nil
}

func (r *platformFixture) FindPull(_ context.Context, branch string) (githubapp.Pull, error) {
	if r.pull.Number == 0 || r.pull.Head.Name != branch {
		return githubapp.Pull{}, githubapp.ErrMissing
	}
	return r.pull, nil
}

func (r *platformFixture) Pull(ctx context.Context, number int64, branch string) (githubapp.Pull, error) {
	if r.pull.Number != number {
		return githubapp.Pull{}, githubapp.ErrMissing
	}
	return r.FindPull(ctx, branch)
}

func (r *platformFixture) Checks(_ context.Context, head string, requirements []githubapp.CheckRequirement) ([]githubapp.Check, error) {
	out := make([]githubapp.Check, 0, len(requirements))
	result := r.checks[head]
	if result == "" {
		result = "missing"
	}
	for _, req := range requirements {
		out = append(out, githubapp.Check{CheckRequirement: req, Head: head, Result: result})
	}
	return out, nil
}

func (r *platformFixture) VerifyContent(_ context.Context, head string, expected snapshot.Snapshot) error {
	actual, ok := r.contents[head]
	if !ok || !slices.EqualFunc(actual.Files, expected.Files, func(a, b snapshot.File) bool { return a.Path == b.Path && a.SHA256 == b.SHA256 }) {
		return githubapp.ErrConflict
	}
	return nil
}

func (r *platformFixture) VerifyHead(ctx context.Context, base, head string, before, after snapshot.Snapshot, _ []string) error {
	inherits, _ := r.ContainsCommit(ctx, base, head)
	if !inherits || r.VerifyContent(ctx, base, before) != nil {
		return githubapp.ErrConflict
	}
	return r.VerifyContent(ctx, head, after)
}

func (r *platformFixture) ContainsCommit(_ context.Context, ancestor, head string) (bool, error) {
	for commit := head; commit != ""; commit = r.parents[commit] {
		if commit == ancestor {
			return true, nil
		}
	}
	return false, nil
}

func (r *platformFixture) pushNewHead() {
	previous := r.head
	r.head = strings.Repeat("2", 40)
	r.contents[r.head], r.parents[r.head] = r.contents[previous], previous
	r.pull.Head.SHA = r.head
}

func (r *platformFixture) close() { r.pull.State = "closed" }

func (r *platformFixture) squash() {
	previous := r.tip
	r.tip = strings.Repeat("3", 40)
	r.contents[r.tip], r.parents[r.tip] = r.contents[r.head], previous
	mergedAt := "2026-11-30T00:00:00Z"
	r.pull.State, r.pull.Merged, r.pull.MergedAt, r.pull.MergeSHA = "closed", true, &mergedAt, r.tip
}
