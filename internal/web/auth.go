package web

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

const (
	sessionCookie  = "eyoradar_session"
	sessionTimeout = 30 * 24 * time.Hour
)

type ctxKey int

const userKey ctxKey = 0

// authActive reports whether at least one account exists. While no user exists,
// auth is dormant and the dashboard stays public (backward compatibility).
func (s *Server) authActive() bool {
	n, err := s.st.CountUsers()
	if err != nil {
		slog.Error("counting users", "error", err)
		return true // fail closed
	}
	return n > 0
}

func (s *Server) userFromRequest(r *http.Request) *store.User {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	u, err := s.st.SessionUser(c.Value)
	if err != nil {
		return nil
	}
	return &u
}

func currentUser(r *http.Request) *store.User {
	u, _ := r.Context().Value(userKey).(*store.User)
	return u
}

func withUser(r *http.Request, u *store.User) *http.Request {
	if u == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), userKey, u))
}

// public resolves the current user (for nav) but never requires one.
func (s *Server) public(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, withUser(r, s.userFromRequest(r)))
	}
}

// authed requires a logged-in user (dashboard internals are always private).
func (s *Server) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.userFromRequest(r)
		if u == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, withUser(r, u))
	}
}

// admin requires an authenticated admin, regardless of auth-active state (there
// is no admin to satisfy it while the users table is empty).
// maxAdminBody caps an admin request body (probe YAML, settings, etc.) — plenty
// for legitimate forms, and an explicit ceiling on what ParseForm will read.
const maxAdminBody = 1 << 20 // 1 MiB

func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.userFromRequest(r)
		if u == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if !u.IsAdmin() {
			http.Error(w, "forbidden: admin only", http.StatusForbidden)
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
		}
		w.Header().Set("Cache-Control", "no-store") // admin pages hold config and secrets: never on disk
		h(w, withUser(r, u))
	}
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if u := s.userFromRequest(r); u != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderLogin(w, "")
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, loginMaxBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	username := r.PostFormValue("username")
	password := r.PostFormValue("password")
	now := time.Now()
	refuse := func(wait time.Duration, first bool) {
		if first { // once per block: refused attempts cost nothing and may come by thousands
			slog.Warn("login refused, too many failures", "user", loginKey(username), "retry_in", wait.Round(time.Minute))
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderLogin(w, "Too many failed attempts for this account. Try again in a few minutes.")
	}
	if wait, first := s.logins.blocked(username, now); wait > 0 {
		refuse(wait, first)
		return
	}
	select {
	case s.logins.hash <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	// Checked again with the slot held: a burst of parallel attempts all
	// passed the first check before any of them had failed.
	if wait, first := s.logins.blocked(username, now); wait > 0 {
		<-s.logins.hash
		refuse(wait, first)
		return
	}
	u, err := s.st.GetUser(username)
	// Constant-time regardless of whether the user exists, so login timing can't
	// be used to enumerate usernames.
	ok := auth.TimingSafeVerify(u.PassHash, err == nil, password)
	<-s.logins.hash
	if !ok {
		s.logins.failed(username, now)
		slog.Warn("login failed", "user", loginKey(username))
		w.WriteHeader(http.StatusUnauthorized)
		s.renderLogin(w, "Invalid username or password.")
		return
	}
	s.logins.succeeded(username)
	token, err := auth.NewSessionToken()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := s.st.CreateSession(token, u.ID, time.Now().Add(sessionTimeout)); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookie(),
		MaxAge: int(sessionTimeout.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// secureCookie reports whether the session cookie should carry the Secure flag:
// forced by secure_cookies, or inferred from an https public_url.
func (s *Server) secureCookie() bool {
	c := s.conf()
	return c.SecureCookies || strings.HasPrefix(c.PublicURL, "https://")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.st.DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookie()})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) renderLogin(w http.ResponseWriter, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	cfg := s.conf()
	// A site_title differing from the stock one is a white-labeled instance:
	// the landing hero then shows it instead of the built-in wordmark.
	custom := ""
	if cfg.SiteTitle != "" && cfg.SiteTitle != config.DefaultSiteTitle {
		custom = cfg.SiteTitle
	}
	data := struct {
		Title       string
		CustomTitle string
		Description string
		Error       string
	}{Title: cfg.SiteTitle, CustomTitle: custom, Description: cfg.Description, Error: errMsg}
	if err := s.loginTmpl.ExecuteTemplate(w, "login", data); err != nil {
		slog.Error("rendering login", "error", err)
	}
}

// navFor returns the nav view data for a rendered full page.
func (s *Server) navFor(r *http.Request) Nav {
	n := Nav{AuthActive: s.authActive(), SiteTitle: s.conf().SiteTitle}
	if u := currentUser(r); u != nil {
		n.Username = u.Username
		n.IsAdmin = u.IsAdmin()
		n.Version = s.version
		if sc := scopeFor(u); sc == nil {
			if c, err := s.st.CountDownNow(15 * time.Minute); err == nil {
				n.DownNow = c
			}
		} else if down, err := s.st.DownNow(15 * time.Minute); err == nil {
			cfg := s.conf()
			for _, t := range down {
				if sc.monitor(cfg, t.Monitor) {
					n.DownNow++
				}
			}
		}
	}
	return n
}

// Nav is the header navigation state shown on full pages.
type Nav struct {
	SiteTitle  string // brand in the top bar (pages carry their own title)
	Username   string // empty = anonymous
	IsAdmin    bool
	AuthActive bool
	DownNow    int // probes currently down (shown to logged-in users only)
	// Version is the running release, shown in the footer to logged-in users
	// only: a public page has no reason to tell which build it runs.
	Version string
}
