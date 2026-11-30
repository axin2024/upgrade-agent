package githubapp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/axin2024/upgrade-agent/internal/snapshot"
)

var oid = regexp.MustCompile(`^[0-9a-f]{40}$`)
var repoComponent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
var refComponent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

func ValidOID(value string) bool { return oid.MatchString(value) }

func (v Location) Valid() bool {
	return v.Installation > 0 && repoComponent.MatchString(v.Owner) && repoComponent.MatchString(v.Name) && ValidBranch(v.Base)
}

func ValidBranch(value string) bool {
	if value == "" || len(value) > 160 || strings.Contains(value, "..") || strings.HasPrefix(value, "upgrade-agent/") {
		return false
	}
	for path := range strings.SplitSeq(value, "/") {
		if !refComponent.MatchString(path) || strings.HasSuffix(path, ".") || strings.HasSuffix(path, ".lock") {
			return false
		}
	}
	return true
}

type reference struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

func (r *Repository) Tip(ctx context.Context, branch string) (string, error) {
	parts := strings.Split(branch, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	var result reference
	err := r.send(ctx, http.MethodGet, "/git/ref/heads/"+strings.Join(parts, "/"), nil, &result)
	if err == nil && !ValidOID(result.Object.SHA) {
		err = ErrConflict
	}
	return result.Object.SHA, err
}

type treeFile struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

type repositoryTree struct {
	sha   string
	files map[string]treeFile
}

func (r *Repository) tree(ctx context.Context, commit string) (repositoryTree, error) {
	if !ValidOID(commit) {
		return repositoryTree{}, ErrConflict
	}
	var c struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := r.send(ctx, http.MethodGet, "/git/commits/"+commit, nil, &c); err != nil {
		return repositoryTree{}, err
	}
	if c.SHA != commit || !ValidOID(c.Tree.SHA) {
		return repositoryTree{}, ErrConflict
	}
	var response struct {
		SHA       string     `json:"sha"`
		Truncated bool       `json:"truncated"`
		Entries   []treeFile `json:"tree"`
	}
	err := r.send(ctx, http.MethodGet, "/git/trees/"+c.Tree.SHA+"?recursive=1", nil, &response)
	if err != nil {
		return repositoryTree{}, err
	}
	if response.Truncated || response.SHA != c.Tree.SHA {
		return repositoryTree{}, ErrConflict
	}
	out := repositoryTree{sha: response.SHA, files: make(map[string]treeFile, len(response.Entries))}
	for _, entry := range response.Entries {
		if entry.Type == "tree" {
			continue
		}
		if _, exists := out.files[entry.Path]; exists || entry.Path == "" || !ValidOID(entry.SHA) {
			return repositoryTree{}, ErrConflict
		}
		out.files[entry.Path] = entry
	}
	return out, nil
}

func blobOID(text string) string {
	hash := sha1.New() // GitHub Git object IDs use Git SHA-1.
	fmt.Fprintf(hash, "blob %d\x00", len(text))
	_, _ = hash.Write([]byte(text))
	return hex.EncodeToString(hash.Sum(nil))
}

func (tree repositoryTree) contains(expected snapshot.Snapshot) bool {
	count := 0
	for name, file := range tree.files {
		if !expected.Includes(name) {
			continue
		}
		want, ok := expected.Find(name)
		if !ok || file.Type != "blob" || (file.Mode != "100644" && file.Mode != "100755") || file.SHA != blobOID(want.Content) {
			return false
		}
		count++
	}
	return count == len(expected.Files)
}

func (r *Repository) VerifyContent(ctx context.Context, commit string, expected snapshot.Snapshot) error {
	value, err := r.tree(ctx, commit)
	if err != nil {
		return err
	}
	if !value.contains(expected) {
		return ErrConflict
	}
	return nil
}

type change struct {
	Path string  `json:"path"`
	Mode string  `json:"mode"`
	Type string  `json:"type"`
	SHA  *string `json:"sha"`
}

func (r *Repository) CreateBranch(ctx context.Context, branch, baseSHA, receipt string, before, after snapshot.Snapshot, allowed []string) (string, error) {
	base, err := r.tree(ctx, baseSHA)
	if err != nil {
		return "", err
	}
	changes, err := approvedDelta(base, before, after, allowed)
	if err != nil {
		return "", err
	}
	prior, err := r.Tip(ctx, branch)
	if err == nil {
		based, err := r.ContainsCommit(ctx, baseSHA, prior)
		if err != nil {
			return "", err
		}
		if !based {
			return "", ErrConflict
		}
		return prior, r.verifyDelta(ctx, prior, base, after, changes)
	}
	if !errors.Is(err, ErrMissing) {
		return "", err
	}
	for _, edit := range changes {
		if edit.SHA == nil {
			continue
		}
		file, _ := after.Find(edit.Path)
		var blob struct {
			SHA string `json:"sha"`
		}
		err = r.send(ctx, http.MethodPost, "/git/blobs", map[string]string{"encoding": "utf-8", "content": file.Content}, &blob)
		if err != nil {
			return "", err
		}
		if blob.SHA != *edit.SHA {
			return "", ErrConflict
		}
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	err = r.send(ctx, http.MethodPost, "/git/trees", map[string]any{"base_tree": base.sha, "tree": changes}, &tree)
	if err != nil {
		return "", err
	}
	if !ValidOID(tree.SHA) {
		return "", ErrConflict
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	err = r.send(ctx, http.MethodPost, "/git/commits", map[string]any{
		"message": "Apply the rehearsed contract upgrade\n\nApproved delivery: " + receipt,
		"parents": []string{baseSHA}, "tree": tree.SHA}, &commit)
	if err != nil {
		return "", err
	}
	if !ValidOID(commit.SHA) {
		return "", ErrConflict
	}
	if err := r.verifyDelta(ctx, commit.SHA, base, after, changes); err != nil {
		return "", err
	}
	tip, err := r.Tip(ctx, r.location.Base)
	if err != nil {
		return "", err
	}
	if tip != baseSHA {
		return "", ErrConflict
	}
	err = r.send(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil)
	// An external create can succeed even when its HTTP response is lost.
	prior, readErr := r.Tip(ctx, branch)
	if readErr != nil {
		if err != nil {
			return "", err
		}
		return "", readErr
	}
	return prior, r.verifyDelta(ctx, prior, base, after, changes)
}

func (r *Repository) VerifyHead(ctx context.Context, baseSHA, head string, before, after snapshot.Snapshot, allowed []string) error {
	based, err := r.ContainsCommit(ctx, baseSHA, head)
	if err != nil {
		return err
	}
	if !based {
		return ErrConflict
	}
	base, err := r.tree(ctx, baseSHA)
	if err != nil {
		return err
	}
	changes, err := approvedDelta(base, before, after, allowed)
	if err != nil {
		return err
	}
	return r.verifyDelta(ctx, head, base, after, changes)
}

func approvedDelta(base repositoryTree, before, after snapshot.Snapshot, allowed []string) ([]change, error) {
	if !base.contains(before) || !slices.Equal(before.Roots, after.Roots) {
		return nil, ErrConflict
	}
	changes := []change{}
	for _, old := range before.Files {
		if _, exists := after.Find(old.Path); !exists {
			if !snapshot.Within(old.Path, allowed) {
				return nil, ErrDenied
			}
			changes = append(changes, change{Path: old.Path, Mode: base.files[old.Path].Mode, Type: "blob"})
		}
	}
	for _, file := range after.Files {
		old, found := before.Find(file.Path)
		if found && old.SHA256 == file.SHA256 {
			continue
		}
		if !snapshot.Within(file.Path, allowed) {
			return nil, ErrDenied
		}
		mode := "100644"
		if found {
			mode = base.files[file.Path].Mode
		}
		sum := blobOID(file.Content)
		changes = append(changes, change{Path: file.Path, Mode: mode, Type: "blob", SHA: &sum})
	}
	if len(changes) == 0 {
		return nil, ErrConflict
	}
	return changes, nil
}

func (r *Repository) verifyDelta(ctx context.Context, head string, base repositoryTree, after snapshot.Snapshot, changes []change) error {
	actual, err := r.tree(ctx, head)
	if err != nil {
		return err
	}
	if !actual.contains(after) {
		return ErrConflict
	}
	changed := map[string]change{}
	for _, item := range changes {
		changed[item.Path] = item
	}
	for name, file := range actual.files {
		if item, ok := changed[name]; ok {
			if item.SHA == nil || file.SHA != *item.SHA || file.Mode != item.Mode || file.Type != item.Type {
				return ErrConflict
			}
		} else if previous, exists := base.files[name]; !exists || previous != file {
			return ErrConflict
		}
	}
	for name := range base.files {
		if _, exists := actual.files[name]; !exists {
			if item, ok := changed[name]; !ok || item.SHA != nil {
				return ErrConflict
			}
		}
	}
	return nil
}

func (r *Repository) ContainsCommit(ctx context.Context, older, head string) (bool, error) {
	if !ValidOID(older) || !ValidOID(head) {
		return false, ErrConflict
	}
	if older == head {
		return true, nil
	}
	var response struct {
		Status    string `json:"status"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	err := r.send(ctx, http.MethodGet, "/compare/"+older+"..."+head+"?per_page=1", nil, &response)
	return response.Status == "ahead" && response.MergeBase.SHA == older, err
}
