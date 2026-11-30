package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Pull struct {
	Number   int64   `json:"number"`
	Draft    bool    `json:"draft"`
	State    string  `json:"state"`
	Merged   bool    `json:"merged"`
	MergedAt *string `json:"merged_at"`
	MergeSHA string  `json:"merge_commit_sha"`
	Head     Ref     `json:"head"`
	Base     Ref     `json:"base"`
}

type Ref struct {
	Name string `json:"ref"`
	SHA  string `json:"sha"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

func (r *Repository) validPull(p Pull, branch string) bool {
	name := r.location.Owner + "/" + r.location.Name
	return p.Number > 0 && p.Head.Name == branch && p.Base.Name == r.location.Base && ValidOID(p.Head.SHA) &&
		strings.EqualFold(p.Head.Repo.FullName, name) && strings.EqualFold(p.Base.Repo.FullName, name) &&
		(!p.Merged || p.State == "closed" && p.MergedAt != nil && ValidOID(p.MergeSHA))
}

func (r *Repository) Pull(ctx context.Context, number int64, branch string) (Pull, error) {
	var result Pull
	err := r.send(ctx, http.MethodGet, "/pulls/"+strconv.FormatInt(number, 10), nil, &result)
	if err == nil && (result.Number != number || !r.validPull(result, branch)) {
		err = ErrConflict
	}
	return result, err
}

func (r *Repository) FindPull(ctx context.Context, branch string) (Pull, error) {
	params := url.Values{"state": {"all"}, "head": {r.location.Owner + ":" + branch}, "base": {r.location.Base}, "per_page": {"2"}}
	var result []Pull
	if err := r.send(ctx, http.MethodGet, "/pulls?"+params.Encode(), nil, &result); err != nil {
		return Pull{}, err
	}
	if len(result) == 0 {
		return Pull{}, ErrMissing
	}
	if len(result) != 1 || !r.validPull(result[0], branch) {
		return Pull{}, ErrConflict
	}
	return r.Pull(ctx, result[0].Number, branch)
}

func (r *Repository) CreateDraft(ctx context.Context, branch, expected, baseSHA, receipt string) (Pull, error) {
	pull, err := r.FindPull(ctx, branch)
	if err == nil {
		return pull, nil
	}
	if !errors.Is(err, ErrMissing) {
		return Pull{}, err
	}
	tip, err := r.Tip(ctx, r.location.Base)
	if err != nil {
		return Pull{}, err
	}
	head, err := r.Tip(ctx, branch)
	if err != nil {
		return Pull{}, err
	}
	if tip != baseSHA || head != expected {
		return Pull{}, ErrConflict
	}
	var created Pull
	err = r.send(ctx, http.MethodPost, "/pulls", map[string]any{
		"title": "Apply the rehearsed contract upgrade", "head": branch, "base": r.location.Base, "draft": true, "maintainer_can_modify": false,
		"body": "This draft includes the changes from the approved rehearsal delivery.\n\nDelivery hash: " + receipt,
	}, &created)
	var read Pull
	var readErr error
	if err == nil && created.Number > 0 {
		read, readErr = r.Pull(ctx, created.Number, branch)
	} else {
		read, readErr = r.FindPull(ctx, branch)
	}
	if readErr != nil {
		if err != nil {
			return read, err
		}
		return read, readErr
	}
	if !read.Draft || read.Head.SHA != expected || read.State != "open" {
		return read, ErrConflict
	}
	return read, nil
}

type CheckRequirement struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	AppID int64  `json:"app_id,omitempty"`
}

type Check struct {
	CheckRequirement
	Result string `json:"result"`
	Head   string `json:"head_sha"`
}

func (r *Repository) Checks(ctx context.Context, sha string, requirements []CheckRequirement) ([]Check, error) {
	if !ValidOID(sha) {
		return nil, ErrConflict
	}
	out := make([]Check, 0, len(requirements))
	for _, wanted := range requirements {
		result := "missing"
		var err error
		if wanted.Kind == "check" {
			result, err = r.readCheck(ctx, sha, wanted)
		} else {
			result, err = r.readStatus(ctx, sha, wanted.Name)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, Check{CheckRequirement: wanted, Head: sha, Result: result})
	}
	return out, nil
}

func (r *Repository) readCheck(ctx context.Context, sha string, wanted CheckRequirement) (string, error) {
	args := url.Values{"check_name": {wanted.Name}, "filter": {"latest"}, "per_page": {"100"}}
	if wanted.AppID != 0 {
		args.Set("app_id", strconv.FormatInt(wanted.AppID, 10))
	}
	var data struct {
		Total int `json:"total_count"`
		Runs  []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			SHA        string `json:"head_sha"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			App        struct {
				ID int64 `json:"id"`
			} `json:"app"`
		} `json:"check_runs"`
	}
	if err := r.send(ctx, http.MethodGet, "/commits/"+sha+"/check-runs?"+args.Encode(), nil, &data); err != nil {
		return "", err
	}
	if data.Total > len(data.Runs) {
		return "", ErrConflict
	}
	var latest int64
	result := "missing"
	for _, run := range data.Runs {
		if run.Name != wanted.Name || run.SHA != sha || run.ID <= latest || (wanted.AppID != 0 && run.App.ID != wanted.AppID) {
			continue
		}
		latest = run.ID
		result = "pending"
		if run.Status == "completed" {
			result = run.Conclusion
			if result != "success" {
				result = "failed"
			}
		}
	}
	return result, nil
}

func (r *Repository) readStatus(ctx context.Context, sha, contextName string) (string, error) {
	var data struct {
		SHA    string `json:"sha"`
		Total  int    `json:"total_count"`
		Values []struct {
			Name  string `json:"context"`
			State string `json:"state"`
		} `json:"statuses"`
	}
	if err := r.send(ctx, http.MethodGet, "/commits/"+sha+"/status?per_page=100", nil, &data); err != nil {
		return "", err
	}
	if data.SHA != sha || data.Total > len(data.Values) {
		return "", ErrConflict
	}
	for _, status := range data.Values {
		if status.Name == contextName {
			if status.State == "success" || status.State == "pending" {
				return status.State, nil
			}
			return "failed", nil
		}
	}
	return "missing", nil
}
