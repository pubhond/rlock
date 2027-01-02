package dashboard

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// KeyName is the file with the key of the dashboard, beside the global config.
	KeyName    = "dashboard.key"
	cookieDays = 400
	signIn     = "Sign in first: run \"rlock dashboard link\" as the user who runs the dashboard, and open the link that it prints."
	// noKey says nothing of where the key is: whoever is refused need not learn the folders of the user.
	noKey = "The dashboard cannot use its key file. Run \"rlock dashboard link\" as the user who runs the dashboard: it says what is wrong."
	// LoginHeader marks a refusal of the login, so that the page can tell it from a 401 of an extension.
	LoginHeader = "X-Rlock-Login"
)

//go:embed login.html
var loginHTML []byte

// loginPolicy lets the page of the login run its one script and nothing else.
var loginPolicy = func() string {
	_, rest, _ := strings.Cut(string(loginHTML), "<script>")
	script, _, _ := strings.Cut(rest, "</script>")
	sum := sha256.Sum256([]byte(script))
	return "default-src 'none'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'"
}()

// KeyFile is where the key of the dashboard is, for a global config.
func KeyFile(globalConfig string) string {
	if globalConfig == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(globalConfig), KeyName)
}

// ReadKey reads the key. A file that others can read is refused: they could sign in with it.
func ReadKey(file string) (string, error) {
	info, err := os.Lstat(file)
	switch {
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a plain file", file)
	case info.Mode().Perm()&0o077 != 0:
		return "", fmt.Errorf("%s can be read by others: run \"chmod 600 %s\", or \"rlock dashboard link -new\" for a new key", file, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if len(key) < 32 {
		return "", fmt.Errorf("%s holds no key: run \"rlock dashboard link -new\"", file)
	}
	return key, nil
}

// NewKey replaces the key, which signs every browser out.
func NewKey(file string) (string, error) { return write(file, os.Rename) }

// write makes a key and puts it in place with rename, which replaces, or with link, which does not.
func write(file string, place func(from, to string) error) (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(random)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	// It is written beside and moved, so that it is never there half, and never open to others.
	tmp, err := os.CreateTemp(filepath.Dir(file), KeyName+".*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(key + "\n"); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return key, place(tmp.Name(), file)
}

// Key reads the key and makes one when there is none yet. Of two that start
// at once only one makes it, and both read the same.
func Key(file string) (string, error) {
	key, err := ReadKey(file)
	if !errors.Is(err, fs.ErrNotExist) {
		return key, err
	}
	if _, err := write(file, os.Link); err != nil && !errors.Is(err, fs.ErrExist) {
		// A disk without links: then the later of two wins.
		return NewKey(file)
	}
	return ReadKey(file)
}

// Link is the address that signs a browser in. The key comes after the #, which
// a browser sends to no server and puts into no Referer.
func Link(base, key string) string {
	return strings.TrimSuffix(base, "/") + "/login#key=" + key
}

// part is what a browser holds of the login. Neither part is the key itself,
// so that what a browser keeps cannot make a new link.
func part(key, name string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("rlock dashboard " + name))
	return hex.EncodeToString(mac.Sum(nil))
}

// cookieName has the port in it: a browser keeps the cookies of all ports of
// one host together, and two dashboards would else take each other's.
func cookieName(r *http.Request) string {
	_, port, err := net.SplitHostPort(r.Host)
	if err != nil || strings.Trim(port, "0123456789") != "" || port == "" {
		port = "80"
	}
	return "rlock_" + port
}

func same(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// login lets nothing through without the two parts of the login, except what signing in needs.
//
// The cookie is for every request. A browser sends it to every server on the
// same host name, whatever the port, so it is not enough for data: all but
// the few static documents also need the page key, which the browser keeps
// for this address and port only and which the page sends in a header.
func (s Server) login(next http.Handler) http.Handler {
	file := s.KeyFile
	if file == "" {
		file = KeyFile(s.GlobalConfig)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read each time: a new key signs everybody out without a restart.
		key, err := ReadKey(file)
		if r.URL.Path == "/login" {
			s.signIn(w, r, key, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		var held string
		if c, err := r.Cookie(cookieName(r)); err == nil {
			held = c.Value
		}
		switch {
		case err != nil:
			refuse(w, r, noKey)
		case !same(held, part(key, "cookie")):
			refuse(w, r, signIn)
		case !static(r) && !same(r.Header.Get(PageHeader), part(key, "page")):
			refuse(w, r, signIn)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// static tells whether a request is for one of the documents that a browser
// loads by address and so without a header: the page, the script of a bundled
// extension and the frame of a third-party one. They hold no data of the user.
func static(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.URL.Path == "/" {
		return true
	}
	parts := strings.Split(r.URL.Path, "/")
	return len(parts) == 4 && parts[0] == "" && parts[1] == "ext" && (parts[3] == "script.js" || parts[3] == "frame")
}

// refuse sends a browser that opens the dashboard to the page of the login, and tells everyone else why.
func refuse(w http.ResponseWriter, r *http.Request, why string) {
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		http.Redirect(w, r, "login", http.StatusSeeOther)
		return
	}
	w.Header().Set(LoginHeader, "required")
	http.Error(w, why, http.StatusUnauthorized)
}

// signIn shows the page of the login, and gives a browser that sends the key its two parts.
func (s Server) signIn(w http.ResponseWriter, r *http.Request, key string, keyErr error) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", loginPolicy)
		w.Write(loginHTML)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "the login takes GET and POST", http.StatusMethodNotAllowed)
		return
	}
	// A form of another website cannot send JSON, and the check of the origin stands before this.
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		http.Error(w, "the key comes as JSON", http.StatusUnsupportedMediaType)
		return
	}
	var sent struct {
		Key string `json:"key"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || json.Unmarshal(body, &sent) != nil {
		http.Error(w, "the key comes as JSON", http.StatusBadRequest)
		return
	}
	switch {
	case keyErr != nil:
		http.Error(w, noKey, http.StatusUnauthorized)
	case !same(strings.TrimSpace(sent.Key), key):
		http.Error(w, "This is not the key of this dashboard. Run \"rlock dashboard link\" again and use the whole link.", http.StatusUnauthorized)
	default:
		http.SetCookie(w, &http.Cookie{
			Name: cookieName(r), Value: part(key, "cookie"), Path: "/",
			MaxAge: cookieDays * 24 * int(time.Hour/time.Second), HttpOnly: true, SameSite: http.SameSiteStrictMode,
			// Behind a proxy that adds TLS the cookie is for TLS only.
			Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		})
		writeJSON(w, map[string]string{"page": part(key, "page")})
	}
}

// Parts are what a browser that signed in with the key holds for the address
// of r: the cookie, and the key of the page for the header PageHeader.
func Parts(r *http.Request, key string) (*http.Cookie, string) {
	return &http.Cookie{Name: cookieName(r), Value: part(key, "cookie")}, part(key, "page")
}
