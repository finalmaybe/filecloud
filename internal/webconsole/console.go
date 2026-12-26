// Package webconsole serves the optional, same-origin browser interface.
package webconsole

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"net/http"
	"strings"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/library"
	"github.com/mingming-cn/filecloud/internal/storage"
)

//go:embed *.html assets locales/*.json
var files embed.FS

type Build struct{ Version, Commit, BuildDate string }
type Config struct {
	Build      Build
	AdminUsers []string
	Catalog    *library.Catalog
	Sessions   *auth.Sessions
	Store      *storage.Store
}
type console struct {
	admins map[string]bool
	Config
	locales map[string]*locale
	origin  *auth.BrowserOrigin
	linkKey []byte
}
type page struct {
	Title, View, Message       string
	SignedIn, Admin, HasAvatar bool
	Data                       any
}

// NewHandler builds the Web routes for one configured public origin.
// The server itself speaks HTTP; remote HTTPS terminates at a local reverse proxy.
func NewHandler(origin *auth.BrowserOrigin, config Config) (http.Handler, error) {
	locales, err := loadLocales()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	c := &console{Config: config, locales: locales, origin: origin, admins: map[string]bool{}}
	for _, name := range config.AdminUsers {
		if _, err := auth.ValidateUsername(name); err != nil {
			return nil, errors.New("invalid configured Web administrator")
		}
		u, err := config.Store.FindUserByUsername(context.Background(), name)
		if err != nil {
			return nil, errors.New("configured Web administrator must already exist")
		}
		c.admins[u.ID] = true
	}
	if config.Store != nil {
		c.linkKey, err = config.Store.ShareSigningKey()
		if err != nil {
			return nil, err
		}
	}
	c.workspaceRoutes(mux)
	mux.HandleFunc("GET /{$}", c.private(func(w http.ResponseWriter, r *http.Request, _ identity) {
		http.Redirect(w, r, "/libraries", http.StatusSeeOther)
	}))
	mux.HandleFunc("GET /login", c.sessionPage(c.loginPage, false))
	mux.HandleFunc("POST /login", c.login)
	mux.HandleFunc("GET "+loginTOTPPath, c.loginTOTPPage)
	mux.HandleFunc("POST "+loginTOTPPath, c.loginTOTP)
	mux.HandleFunc("POST /logout", c.private(c.logout))
	mux.HandleFunc("GET /user-settings", c.private(c.userSettings))
	mux.HandleFunc("POST /user-settings", c.private(c.setUserLanguage))
	mux.HandleFunc("POST /user-settings/username", c.private(c.setUsername))
	mux.HandleFunc("GET /user-settings/security", c.private(c.accountSecurity))
	mux.HandleFunc("POST /user-settings/security/password", c.private(c.changePassword))
	mux.HandleFunc("POST /user-settings/security/totp/setup", c.private(c.prepareTOTP))
	mux.HandleFunc("POST /user-settings/security/totp/enable", c.private(c.changeTOTP(true)))
	mux.HandleFunc("POST /user-settings/security/totp/disable", c.private(c.changeTOTP(false)))
	mux.HandleFunc("GET "+avatarPath, c.private(c.avatar))
	mux.HandleFunc("POST "+avatarPath, c.private(c.uploadAvatar))
	mux.HandleFunc("GET /libraries", c.private(func(w http.ResponseWriter, r *http.Request, who identity) {
		defaults, err := c.Store.Defaults(r.Context())
		if err != nil {
			c.problem(w, r, who, err)
			return
		}
		c.show(w, r, who, 200, c.locale(r).text("我的资料库"), "libraries", defaults, "")
	}))
	mux.HandleFunc("GET /libraries/{library}", c.private(c.libraryDetail))
	mux.HandleFunc("GET /libraries/{library}/app-passwords", c.private(c.appPasswords))
	mux.HandleFunc("POST /libraries/{library}/app-passwords", c.private(c.appPasswords))
	mux.HandleFunc("POST /libraries/{library}/app-passwords/{credential}/revoke", c.private(c.revokePassword))
	mux.HandleFunc("GET /libraries/{library}/trash", c.private(c.trash))
	mux.HandleFunc("POST /libraries/{library}/trash/move", c.private(c.moveTrash))
	mux.HandleFunc("POST /libraries/{library}/trash/restore", c.private(c.restoreTrash))
	mux.HandleFunc("POST /libraries/{library}/trash/restore-selected", c.private(c.restoreSelectedTrash))
	mux.HandleFunc("POST /libraries/{library}/trash/delete", c.private(c.deleteTrash))
	mux.HandleFunc("GET /libraries/{library}/retention", c.private(c.retention))
	mux.HandleFunc("POST /libraries/{library}/retention", c.private(c.retention))
	mux.HandleFunc("GET /libraries/{library}/file-preview", c.private(c.previewFile))
	mux.HandleFunc("GET /libraries/{library}/file-history", c.private(c.fileHistory))
	mux.HandleFunc("GET /libraries/{library}/file-history/download", c.private(c.downloadVersion))
	mux.HandleFunc("POST /libraries/{library}/file-history/restore", c.private(c.restoreVersion))
	mux.HandleFunc("POST /libraries/{library}/file-history/delete", c.private(c.deleteVersion))
	mux.HandleFunc("GET /settings", c.admin(c.settings))
	mux.HandleFunc("POST /settings/webdav", c.admin(c.setWebDAV))
	mux.HandleFunc("POST /settings/history-concurrency", c.admin(c.setHistoryConcurrency))
	mux.HandleFunc("GET /overview", c.admin(c.overview))
	mux.HandleFunc("GET /accounts", c.admin(c.accounts))
	mux.HandleFunc("POST /accounts/create", c.admin(c.saveAccount))
	mux.HandleFunc("POST /accounts/reset", c.admin(c.saveAccount))
	mux.HandleFunc("POST /accounts/{account}/clear-totp", c.admin(c.clearAccountTOTP))
	mux.HandleFunc("POST /accounts/{account}/delete", c.admin(c.deleteAccount))
	for _, name := range []string{"assets/console.css", "assets/experience.css", "assets/discover.js", "assets/discover-web.js", "assets/file-tools.js", "assets/atlas.svg", "assets/console.js", "assets/share-links.js", "assets/page-end.js", "assets/trash-selection.js", "assets/i18n.js", "assets/local-time.js", "assets/byte-size.js", "assets/file-icon.js", "assets/file-search.js", "assets/file-filters.js", "assets/file-sort.js", "assets/folder-sizes.js", "assets/libraries.js", "assets/files.js", "assets/file-actions.js", "assets/uploads.js", "assets/upload-transfer.js", "assets/folder-upload.js", "assets/viewer.js", "assets/sheet-tabs.js", "assets/viewer.css", "assets/office-preview.css"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, files, name)
		})
	}
	mux.HandleFunc("GET /", c.sessionPage(func(w http.ResponseWriter, r *http.Request, _ identity) {
		c.render(w, r, 404, page{Title: c.locale(r).text("页面不存在"), View: "missing"})
	}, false))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		if status := origin.RequestStatus(r); status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path != avatarPath && !strings.HasPrefix(r.URL.Path, "/s/") {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			if err := r.ParseForm(); err != nil {
				c.httpError(w, r, "无效表单", 400)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func (c *console) render(w http.ResponseWriter, r *http.Request, status int, p page) {
	if p.View == "library" || p.View == "discover" {
		// The directory viewer needs a frame for the browser's native PDF reader.
		w.Header().Set("Content-Security-Policy", w.Header().Get("Content-Security-Policy")+"; frame-src 'self'")
	}
	p.Message = c.locale(r).text(p.Message)
	c.renderTemplate(w, r, status, "shell.html", p)
}

func (c *console) renderTemplate(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	l := c.locale(r)
	w.Header().Set("Content-Language", l.tag)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	var body bytes.Buffer
	if err := l.shell.ExecuteTemplate(&body, name, data); err != nil {
		c.httpError(w, r, "页面暂不可用", 500)
		return
	}
	w.WriteHeader(status)
	_, _ = body.WriteTo(w)
}
