package catalog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/pubhond/rlock/download"
)

// Fetch downloads items with f and reports each one that ends. A file whose
// download fails because of the network itself is tried again with the curl
// binary, which may know a way out that this program does not. With
// RLOCK_USE_CURL set, only curl is used. Both go through the same checks.
func Fetch(ctx context.Context, f *download.Fetcher, items []download.Item, report func(download.Result)) error {
	if err := download.Check(items); err != nil {
		return err
	}
	tell := func(r download.Result) { report(explained(r, items)) }
	if os.Getenv("RLOCK_USE_CURL") == "" {
		client := *f.Client
		client.Transport = hubTransport{client.Transport}
		f.Client = &client
		var again []download.Item
		err := f.Run(ctx, items, func(r download.Result) {
			if r.Error == "" || !transportError(errors.New(r.Error)) {
				tell(r)
				return
			}
			slog.WarnContext(ctx, "fetch failed, falling back to curl", "name", r.Name, "error", r.Error)
			again = append(again, itemNamed(items, r.Name))
		})
		if err != nil || len(again) == 0 {
			return err
		}
		items = again
	}
	// One at a time, so that the speed limit of curl is that of all of them.
	c := download.New(f.Dir, 0, 1)
	c.Within = f.Within
	c.Get = func(ctx context.Context, it download.Item, part string) (string, error) {
		return curlGet(ctx, it.URL, part, f.Speed())
	}
	return c.Run(ctx, items, tell)
}

func itemNamed(items []download.Item, name string) download.Item {
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	return download.Item{Name: name}
}

// explained adds what to do when the Hub wants a token.
func explained(r download.Result, items []download.Item) download.Result {
	refused := strings.Contains(r.Error, "answered 401") || strings.Contains(r.Error, "answered 403")
	if refused && onHub(itemNamed(items, r.Name).URL) {
		r.Error += ". The machine that downloads needs a HuggingFace token with access to this repo"
	}
	return r
}

// onHub reports whether an address is on the Hub itself. Only there may its
// token go: not to the servers that the Hub redirects to.
func onHub(address string) bool {
	hub, ok := theHub()
	return ok && sameOrigin(address, hub.base())
}

func theHub() (HuggingFaceProvider, bool) {
	p, _ := Get("huggingface")
	hub, ok := p.(HuggingFaceProvider)
	return hub, ok
}

// hubTransport asks the Hub again with the token when it refuses a file. The
// token is added to that one request here, so a redirect cannot take it along.
type hubTransport struct{ next http.RoundTripper }

func (t hubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden || !onHub(req.URL.String()) {
		return resp, err
	}
	token := hubToken(req.Context())
	if token == "" {
		return resp, nil
	}
	resp.Body.Close()
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return next.RoundTrip(req)
}

// hubToken is the token for the Hub on this machine, or empty.
func hubToken(ctx context.Context) string {
	hub, _ := theHub()
	token, err := hub.token()
	if err != nil {
		slog.WarnContext(ctx, "could not read the HuggingFace token", "error", err)
	}
	return token
}

// curlGet downloads address to part with the curl binary and says its content
// type. Like hubTransport, it uses the token only once the Hub asks for it.
func curlGet(ctx context.Context, address, part string, rate int64) (string, error) {
	kind, status, err := curl(ctx, address, part, "", rate)
	if (status == "401" || status == "403") && onHub(address) {
		if token := hubToken(ctx); token != "" {
			kind, _, err = curl(ctx, address, part, token, rate)
		}
	}
	return kind, err
}

// curl runs curl once. Everything goes through stdin, so that neither the
// address nor the token appears in the list of processes. curl itself keeps a
// token from other hosts that it is redirected to.
func curl(ctx context.Context, address, part, token string, rate int64) (kind, status string, err error) {
	config := "url = " + curlQuote(address) + "\n" +
		"output = " + curlQuote(part) + "\n" +
		"write-out = \"%{http_code} %{content_type}\"\n" +
		"silent\n" +
		"show-error\n" +
		"location\n" +
		"fail\n" +
		"globoff\n" +
		"proto = \"=http,https\"\n" +
		"proto-redir = \"=http,https\"\n" +
		"speed-limit = 1\n" +
		"speed-time = 30\n"
	if rate > 0 {
		config += fmt.Sprintf("limit-rate = %d\n", rate)
	}
	if token != "" {
		config += "oauth2-bearer = " + curlQuote(token) + "\n"
	}
	cmd := exec.CommandContext(ctx, "curl", "--config", "-")
	cmd.Stdin = strings.NewReader(config)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	err = cmd.Run()
	status, kind, _ = strings.Cut(strings.TrimSpace(out.String()), " ")
	switch {
	case err == nil:
		return kind, status, nil
	case len(status) == 3 && status >= "400":
		return "", status, fmt.Errorf("curl: the server answered %s", status)
	case said.Len() > 0:
		return "", status, fmt.Errorf("curl: %w: %s", err, Redact(strings.TrimSpace(said.String())))
	}
	return "", status, fmt.Errorf("curl: %w", err)
}

// curlQuote quotes a value for curl's --config file, where a line break would
// start another option.
func curlQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\v", `\v`).Replace(s) + `"`
}

// transportError reports whether a download failure means the network itself
// failed, so that trying curl is worthwhile. A definitive server answer (404,
// 401, ...) or a local problem (no disk, a name in the way) must not retry.
func transportError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, marker := range []string{
		"the server answered ",
		"the server sent ",
		"the server has ",
		"the server refused ",
		"not enough disk space",
		"the checksum was wrong",
		"a file with this name exists",
		"something else with this name",
		"leads out of the folder",
		"this address does not work",
		"bytes, expected",
	} {
		if strings.Contains(msg, marker) {
			return false
		}
	}
	return true
}
