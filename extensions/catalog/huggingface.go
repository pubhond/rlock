package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// hfHost is the only host parseHFRef accepts for Hugging Face URLs.
const hfHost = "huggingface.co"

// hfDefaultClient is the client used when the provider does not inject one.
var hfDefaultClient = &http.Client{Timeout: 30 * time.Second}

// HuggingFaceProvider resolves and describes models and datasets on the
// Hugging Face Hub. API defaults to https://huggingface.co and is injectable so
// tests can point it at an httptest.Server.
type HuggingFaceProvider struct {
	Token  string
	Client *http.Client
	API    string
}

func init() { Register(HuggingFaceProvider{}) }

// Name is the provider name in the registry.
func (HuggingFaceProvider) Name() string { return "huggingface" }

// Resolve lists the files of repo (org/name) at rev. It accepts "org/name",
// "org/name:REVISION", either with "models/" or "datasets/" in front, or a
// https://huggingface.co[/datasets]/org/name[/tree/REV] URL.
func (p HuggingFaceProvider) Resolve(ctx context.Context, ref string) ([]File, error) {
	repo, rev, kind, err := parseHFRef(ref)
	if err != nil {
		return nil, redact(err)
	}
	items, treeKind, err := p.tree(ctx, repo, rev, kind)
	if err != nil {
		return nil, redact(err)
	}
	if kind == "" {
		kind = treeKind
	}
	base := p.base()
	files := make([]File, 0, len(items))
	for _, it := range items {
		if !isHFBlob(it.Type) || it.Path == "" {
			continue
		}
		files = append(files, File{
			Path:   it.Path,
			URL:    resolveURL(base, repo, kind, rev, it.Path),
			Size:   hfFileSize(it.Size, it.LFS.Size),
			SHA256: it.LFS.sum(),
		})
	}
	return files, nil
}

// Describe returns one entry for repo, falling back to the datasets API when
// the models API has no such model.
func (p HuggingFaceProvider) Describe(ctx context.Context, ref string) (*Entry, error) {
	repo, rev, kind, err := parseHFRef(ref)
	if err != nil {
		return nil, redact(err)
	}
	info, infoKind, err := p.info(ctx, repo, rev, kind)
	if err != nil {
		return nil, redact(err)
	}
	if kind == "" {
		kind = infoKind
	}
	entry := &Entry{
		Name:        path.Base(repo),
		Kind:        kind,
		Description: anyString(info.CardData.Description),
		Provider:    p.Name(),
		Source:      hfRef(repo, rev, kind),
		Licence:     anyStrings(info.CardData.Licence),
		Tags:        info.Tags,
	}
	if len(entry.Tags) == 0 {
		entry.Tags = info.CardData.Tags
	}
	base := p.base()
	for _, sib := range info.Siblings {
		size := hfFileSize(sib.Size, sib.LFS.Size)
		entry.Size += size
		entry.Files = append(entry.Files, File{
			Path:   sib.RFilename,
			URL:    resolveURL(base, repo, kind, rev, sib.RFilename),
			Size:   size,
			SHA256: sib.LFS.sum(),
		})
	}
	return entry, nil
}

// hfTreeItem is one entry of the HF tree API response.
type hfTreeItem struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  hfLFS  `json:"lfs"`
}

// hfLFS describes a large file. The tree API calls its SHA256 "oid" and the
// info API calls it "sha256".
type hfLFS struct {
	OID    string `json:"oid"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (l hfLFS) sum() string { return cmp.Or(l.SHA256, l.OID) }

// hfInfo is the loose subset of the HF model/dataset info response we use.
type hfInfo struct {
	Tags     []string `json:"tags"`
	CardData struct {
		Description any      `json:"description"`
		Licence     any      `json:"license"`
		Tags        []string `json:"tags"`
	} `json:"cardData"`
	Siblings []struct {
		RFilename string `json:"rfilename"`
		Size      int64  `json:"size"`
		LFS       hfLFS  `json:"lfs"`
	} `json:"siblings"`
}

// tree lists the files of repo at rev. When the reference does not state a kind
// it tries the other endpoint (datasets or models) when the first answers 404
// or a token-gated 401/403; an explicit kind never falls back across kinds.
func (p HuggingFaceProvider) tree(ctx context.Context, repo, rev string, hint Kind) ([]hfTreeItem, Kind, error) {
	first, second := hfOrder(hint)
	items, status, err := p.treeKind(ctx, first, repo, rev)
	if err != nil {
		return nil, "", err
	}
	if hint == "" && (status == http.StatusNotFound || status == http.StatusUnauthorized || status == http.StatusForbidden) {
		slog.WarnContext(ctx, "huggingface repo not found, trying the other endpoint", "repo", repo, "kind", first)
		firstStatus := status
		items, status, err = p.treeKind(ctx, second, repo, rev)
		if err != nil {
			return nil, "", err
		}
		first = second
		// A gated repo on the first endpoint followed by a miss on the second
		// is still a gated repo, not a missing one.
		if status == http.StatusNotFound && (firstStatus == http.StatusUnauthorized || firstStatus == http.StatusForbidden) {
			status = firstStatus
		}
	}
	if status != http.StatusOK {
		return nil, "", hfRepoError(repo, status)
	}
	return items, hfKind(first), nil
}

// treeKind lists all files of repo at rev for one endpoint, following the
// Link rel="next" pagination. The bearer token is only sent to the API origin.
func (p HuggingFaceProvider) treeKind(ctx context.Context, kind, repo, rev string) ([]hfTreeItem, int, error) {
	base := p.base()
	next := base + fmt.Sprintf("/api/%s/%s/tree/%s?recursive=1&blobs=true", kind, repo, url.PathEscape(rev))
	var items []hfTreeItem
	seen := map[string]bool{}
	for next != "" {
		if seen[next] {
			return nil, http.StatusOK, errors.New("huggingface: pagination loop")
		}
		seen[next] = true
		resp, err := p.get(ctx, next)
		if err != nil {
			return nil, 0, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, resp.StatusCode, nil
		}
		var page []hfTreeItem
		decodeErr := json.NewDecoder(resp.Body).Decode(&page)
		link := resp.Header.Get("Link")
		resp.Body.Close()
		if decodeErr != nil {
			return nil, http.StatusOK, decodeErr
		}
		items = append(items, page...)
		next = nextLink(link, next)
	}
	return items, http.StatusOK, nil
}

// info returns the repo info and its kind. Like tree, it only tries the other
// endpoint when the reference does not state a kind, and it keeps a gated
// 401/403 over a second lookup that answers 404.
func (p HuggingFaceProvider) info(ctx context.Context, repo, rev string, hint Kind) (*hfInfo, Kind, error) {
	first, second := hfOrder(hint)
	info, status, err := p.infoKind(ctx, first, repo, rev)
	if err != nil {
		return nil, "", err
	}
	if hint == "" && (status == http.StatusNotFound || status == http.StatusUnauthorized || status == http.StatusForbidden) {
		slog.WarnContext(ctx, "huggingface repo not found, trying the other endpoint", "repo", repo, "kind", first)
		firstStatus := status
		info, status, err = p.infoKind(ctx, second, repo, rev)
		if err != nil {
			return nil, "", err
		}
		first = second
		if status == http.StatusNotFound && (firstStatus == http.StatusUnauthorized || firstStatus == http.StatusForbidden) {
			status = firstStatus
		}
	}
	if status != http.StatusOK {
		return nil, "", hfRepoError(repo, status)
	}
	return info, hfKind(first), nil
}

func (p HuggingFaceProvider) infoKind(ctx context.Context, kind, repo, rev string) (*hfInfo, int, error) {
	var info hfInfo
	status, err := p.getJSON(ctx, fmt.Sprintf("/api/%s/%s/revision/%s?blobs=true", kind, repo, url.PathEscape(rev)), &info)
	if err != nil {
		return nil, status, err
	}
	return &info, status, nil
}

// getJSON GETs path and decodes a 200 response into v. It returns the HTTP
// status after the token retry, leaving non-200 handling to the caller.
func (p HuggingFaceProvider) getJSON(ctx context.Context, path string, v any) (int, error) {
	resp, err := p.get(ctx, p.base()+path)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

// get GETs rawurl, retrying once with the bearer token when a 401/403 comes
// back without one. The token is read lazily, only for the API origin, so a
// corrupt tokens file does not block anonymous access to public repos.
func (p HuggingFaceProvider) get(ctx context.Context, rawurl string) (*http.Response, error) {
	resp, err := p.do(ctx, rawurl, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return resp, nil
	}
	if !sameOrigin(rawurl, p.base()) {
		return resp, nil
	}
	token, err := p.token()
	if err != nil {
		resp.Body.Close()
		return nil, err
	}
	if token == "" {
		return resp, nil
	}
	resp.Body.Close()
	return p.do(ctx, rawurl, token)
}

// token returns the configured token, or the stored/environment token for the
// provider when none is configured.
func (p HuggingFaceProvider) token() (string, error) {
	if p.Token != "" {
		return p.Token, nil
	}
	return Token(p.Name())
}

// do performs one authenticated-or-not GET.
func (p HuggingFaceProvider) do(ctx context.Context, rawurl, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return p.client().Do(req)
}

// client returns the injectable client, or a default client with a timeout.
func (p HuggingFaceProvider) client() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return hfDefaultClient
}

// base returns the injectable API origin, defaulting to the HF Hub.
func (p HuggingFaceProvider) base() string {
	if p.API != "" {
		return strings.TrimRight(p.API, "/")
	}
	return "https://huggingface.co"
}

// hfRef writes a reference that says its kind, so that it always means the same
// repo: a model and a dataset may share a name.
func hfRef(repo, rev string, kind Kind) string {
	prefix := "models/"
	if kind == KindDataset {
		prefix = "datasets/"
	}
	return prefix + repo + ":" + rev
}

// hfRefOfKind is ref for a repo of this kind. It fails when ref says another kind.
func hfRefOfKind(ref string, kind Kind) (string, error) {
	repo, rev, is, err := parseHFRef(ref)
	if err != nil || kind == "" {
		return ref, err
	}
	if is != "" && is != kind {
		return "", fmt.Errorf("huggingface: %s is a %s, not a %s", repo, is, kind)
	}
	return hfRef(repo, rev, kind), nil
}

// hfPages are the first parts of huggingface.co addresses that are no owner.
var hfPages = []string{"api", "blog", "collections", "docs", "learn", "organizations", "papers", "posts", "spaces", "tasks"}

// isHFRepoURL reports whether ref is the page of a repo, not that of one file.
func isHFRepoURL(ref string) bool {
	u, err := url.Parse(ref)
	if err != nil || !strings.EqualFold(u.Hostname(), hfHost) {
		return false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if parts[0] == "datasets" {
		parts = parts[1:]
	}
	return (len(parts) == 2 || len(parts) >= 4 && parts[2] == "tree") && !slices.Contains(hfPages, parts[0])
}

// parseHFRef splits a reference into repo (org/name), revision and kind. Kind
// is empty for a bare "org/name" reference, and set for one that names a model
// or a dataset.
func parseHFRef(ref string) (repo, rev string, kind Kind, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", "", errors.New("huggingface: empty reference")
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		u, err := url.Parse(ref)
		if err != nil {
			return "", "", "", fmt.Errorf("huggingface: %q: %w", ref, err)
		}
		if !strings.EqualFold(u.Hostname(), hfHost) {
			return "", "", "", fmt.Errorf("huggingface: %q is not a huggingface.co URL", ref)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		kind = KindModel
		if len(parts) > 0 && parts[0] == "datasets" {
			kind = KindDataset
			parts = parts[1:]
		}
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", "", "", fmt.Errorf("huggingface: %q is not a repo URL", ref)
		}
		repo = parts[0] + "/" + parts[1]
		if len(parts) >= 4 && parts[2] == "tree" {
			rev = strings.Join(parts[3:], "/")
		} else {
			rev = "main"
		}
		return repo, rev, kind, nil
	}
	if before, after, ok := strings.Cut(ref, ":"); ok {
		repo, rev = before, after
	} else {
		repo = ref
	}
	if owner, rest, _ := strings.Cut(repo, "/"); strings.Contains(rest, "/") {
		switch owner {
		case "models":
			kind, repo = KindModel, rest
		case "datasets":
			kind, repo = KindDataset, rest
		}
	}
	if err := checkRepo(repo); err != nil {
		return "", "", "", err
	}
	if rev == "" {
		rev = "main"
	}
	return repo, rev, kind, nil
}

// checkRepo requires an org/name pair with no further slashes.
func checkRepo(repo string) error {
	org, name, ok := strings.Cut(repo, "/")
	if !ok || org == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("huggingface: %q is not an org/name repo", repo)
	}
	return nil
}

// isHFBlob reports whether a tree entry is a file rather than a directory.
func isHFBlob(t string) bool { return t == "file" || t == "blob" }

// resolveURL builds the download URL for one file in repo at rev. The revision
// is escaped so a slash in a revision such as refs/convert/parquet is not
// treated as a path separator.
func resolveURL(base, repo string, kind Kind, rev, filePath string) string {
	prefix := repo
	if kind == KindDataset {
		prefix = "datasets/" + repo
	}
	parts := strings.Split(filePath, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return fmt.Sprintf("%s/%s/resolve/%s/%s", base, prefix, url.PathEscape(rev), strings.Join(parts, "/"))
}

// hfOrder returns the endpoints to try, datasets first when the hint names one.
func hfOrder(hint Kind) (first, second string) {
	if hint == KindDataset {
		return "datasets", "models"
	}
	return "models", "datasets"
}

// hfKind maps an API endpoint name to its catalog kind.
func hfKind(api string) Kind {
	if api == "datasets" {
		return KindDataset
	}
	return KindModel
}

// hfRepoError turns a final HTTP status into a helpful error. A 401/403 means
// the repo is missing, gated, or needs a token; those are indistinguishable.
func hfRepoError(repo string, status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("huggingface %s: not found, or it needs a token", repo)
	case http.StatusNotFound:
		return fmt.Errorf("huggingface %s: %s", repo, http.StatusText(status))
	default:
		return fmt.Errorf("huggingface %s: %s", repo, http.StatusText(status))
	}
}

// hfFileSize prefers the top-level size and falls back to the LFS size.
func hfFileSize(size, lfs int64) int64 {
	if size > 0 {
		return size
	}
	return lfs
}

// nextLink returns the URL of the Link header's rel="next", resolved against
// base when relative, or "" when there is no next page.
func nextLink(header, base string) string {
	for _, part := range strings.Split(header, ",") {
		link, params, ok := strings.Cut(part, ";")
		if !ok {
			continue
		}
		link = strings.Trim(strings.TrimSpace(link), "<>")
		if link == "" || !relMatches(params, "next") {
			continue
		}
		u, err := url.Parse(link)
		if err != nil {
			continue
		}
		if !u.IsAbs() {
			b, err := url.Parse(base)
			if err != nil {
				continue
			}
			u = b.ResolveReference(u)
		}
		return u.String()
	}
	return ""
}

// relMatches reports whether the parameter list holds rel=want.
func relMatches(params, want string) bool {
	for _, p := range strings.Split(params, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || !strings.EqualFold(key, "rel") {
			continue
		}
		if strings.EqualFold(strings.Trim(strings.TrimSpace(value), `"`), want) {
			return true
		}
	}
	return false
}

// sameOrigin reports whether two URLs share a scheme and host.
func sameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// redact removes any stored or environment token values from an error, so a
// token never leaks into a log or response.
func redact(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(Redact(err.Error()))
}

// anyString returns the string value of v, or "" when it is not a string.
func anyString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// anyStrings is anyString for a value that may also be a list of strings.
func anyStrings(v any) string {
	list, ok := v.([]any)
	if !ok {
		return anyString(v)
	}
	var all []string
	for _, item := range list {
		if s := anyString(item); s != "" {
			all = append(all, s)
		}
	}
	return strings.Join(all, ", ")
}
