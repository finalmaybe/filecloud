package webconsole

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

type identity struct {
	user  string
	admin bool
	storage.WebProfile
}
type privatePage func(http.ResponseWriter, *http.Request, identity)

func (c *console) current(r *http.Request) (identity, error) {
	cookie, err := r.Cookie(auth.BrowserCookieName)
	if err != nil {
		return identity{}, storage.ErrSessionNotFound
	}
	id, err := c.Sessions.BrowserUser(r.Context(), cookie.Value)
	if err != nil {
		return identity{}, err
	}
	profile, err := c.Store.WebProfile(r.Context(), id)
	return identity{user: id, admin: c.admins[id], WebProfile: profile}, err
}
func (c *console) private(next privatePage) http.HandlerFunc {
	return c.sessionPage(next, true)
}

func (c *console) sessionPage(next privatePage, requireLogin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := c.current(r)
		if errors.Is(err, storage.ErrSessionNotFound) {
			if !requireLogin {
				next(w, r, identity{})
			} else if r.Method == http.MethodPost {
				c.httpError(w, r, "请重新登录", 401)
			} else {
				if r.Pattern == "GET /libraries/{library}/link" {
					// A desktop sharing request may arrive before the independent browser login.
					http.SetCookie(w, &http.Cookie{Name: "filecloud_link_return", Value: url.QueryEscape(r.URL.RequestURI()), Path: "/login", MaxAge: 300, Secure: c.origin.Secure(), HttpOnly: true, SameSite: http.SameSiteLaxMode})
				}
				http.Redirect(w, r, "/login", 303)
			}
			return
		}
		if err != nil {
			c.httpError(w, r, "会话暂不可用", 503)
			return
		}
		selected := c.locales[string(who.Language)]
		if selected == nil {
			selected = c.locale(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), localeKey{}, selected))
		if lib := r.PathValue("library"); lib != "" {
			done := c.Store.UseLibrary(who.user, lib)
			defer done()
		}
		next(w, r, who)
	}
}
func (c *console) admin(next privatePage) http.HandlerFunc {
	return c.private(func(w http.ResponseWriter, r *http.Request, who identity) {
		if !who.admin {
			c.show(w, r, who, 403, c.locale(r).text("需要管理员权限"), "error", nil, "此操作仅对服务器本机授权的管理员开放。")
			return
		}
		next(w, r, who)
	})
}
func (c *console) cookie(value string, expires time.Time) *http.Cookie {
	return &http.Cookie{Name: auth.BrowserCookieName, Value: value, Path: "/", HttpOnly: true, Secure: c.origin.Secure(), SameSite: http.SameSiteLaxMode, Expires: expires}
}
func (c *console) clearCookie(w http.ResponseWriter) {
	expired := c.cookie("", time.Unix(1, 0))
	expired.MaxAge = -1
	http.SetCookie(w, expired)
}

const (
	passwordChangedLoginResult = "password-change"
	totpEnabledLoginResult     = "totp-enabled"
	totpDisabledLoginResult    = "totp-disabled"
	pendingLoginCookieName     = "filecloud_pending_login"
	loginTOTPPath              = "/login/totp"
	loginExpiredResult         = "login-expired"
)

func (c *console) loginPage(w http.ResponseWriter, r *http.Request, _ identity) {
	notice := ""
	switch r.URL.Query().Get("done") {
	case passwordChangedLoginResult:
		notice = "密码已修改。请使用新密码重新登录。"
	case totpEnabledLoginResult:
		notice = "两步验证已开启。请等待认证器生成新的验证码，再重新登录。"
	case totpDisabledLoginResult:
		notice = "两步验证已关闭。请重新登录。"
	case loginExpiredResult:
		notice = "登录验证已失效，请重新输入账号密码。"
	}
	c.render(w, r, http.StatusOK, page{Title: c.locale(r).text("账号登录"), View: "login", Data: c.locale(r).text(notice)})
}

func (c *console) pendingLoginCookie(w http.ResponseWriter, ticket string) {
	age := int(auth.PendingLoginLifetime.Seconds())
	if ticket == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: pendingLoginCookieName, Value: ticket, Path: "/login", MaxAge: age, HttpOnly: true, Secure: c.origin.Secure(), SameSite: http.SameSiteStrictMode})
}

func pendingLoginTicket(r *http.Request) string {
	cookie, err := r.Cookie(pendingLoginCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (c *console) login(w http.ResponseWriter, r *http.Request) {
	old := pendingLoginTicket(r)
	if old != "" {
		c.Sessions.CancelBrowserLogin(old)
	}
	session, ticket, err := c.Sessions.StartBrowserLoginOnDevice(r.Context(), r.PostForm.Get("username"), r.PostForm.Get("password"), r.RemoteAddr, browserDevice(r.UserAgent()))
	if ticket != "" {
		c.pendingLoginCookie(w, ticket)
		http.Redirect(w, r, loginTOTPPath, http.StatusSeeOther)
		return
	}
	if old != "" {
		c.pendingLoginCookie(w, "")
	}
	if err != nil {
		c.loginError(w, r, "login", "账号登录", err)
		return
	}
	c.finishLogin(w, r, session)
}

func (c *console) loginTOTPPage(w http.ResponseWriter, r *http.Request) {
	if !c.Sessions.PendingBrowserLogin(pendingLoginTicket(r)) {
		c.restartLogin(w, r, "/login?done="+loginExpiredResult)
		return
	}
	c.render(w, r, http.StatusOK, page{Title: c.locale(r).text("两步验证"), View: "login-totp"})
}

func (c *console) loginTOTP(w http.ResponseWriter, r *http.Request) {
	ticket := pendingLoginTicket(r)
	if r.PostForm.Get("cancel") == "yes" {
		c.Sessions.CancelBrowserLogin(ticket)
		c.restartLogin(w, r, "/login")
		return
	}
	session, err := c.Sessions.CompleteBrowserLogin(r.Context(), ticket, r.PostForm.Get("totp_code"))
	if errors.Is(err, auth.ErrPendingLogin) {
		c.restartLogin(w, r, "/login?done="+loginExpiredResult)
		return
	}
	if err != nil {
		c.loginError(w, r, "login-totp", "两步验证", err)
		return
	}
	c.pendingLoginCookie(w, "")
	c.finishLogin(w, r, session)
}

func (c *console) restartLogin(w http.ResponseWriter, r *http.Request, destination string) {
	if pendingLoginTicket(r) != "" {
		c.pendingLoginCookie(w, "")
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (c *console) loginError(w http.ResponseWriter, r *http.Request, view, title string, err error) {
	status, msg := http.StatusServiceUnavailable, "登录服务暂不可用"
	switch {
	case errors.Is(err, auth.ErrInvalidLogin):
		status, msg = http.StatusBadRequest, "请检查用户名和密码格式"
	case errors.Is(err, auth.ErrCredentials):
		status, msg = http.StatusUnauthorized, "用户名或密码错误"
	case errors.Is(err, auth.ErrTOTPCode):
		status, msg = http.StatusUnauthorized, "请输入认证器中新的 6 位验证码。"
	case errors.Is(err, storage.ErrTOTPLimit):
		status, msg = http.StatusTooManyRequests, "验证码尝试次数过多，请在 5 分钟后重试。"
		w.Header().Set("Retry-After", strconv.Itoa(int(storage.TOTPAttemptWindow.Seconds())))
	case errors.Is(err, auth.ErrKDFBusy):
		status, msg = http.StatusTooManyRequests, "登录繁忙，请稍后再试"
		w.Header().Set("Retry-After", "1")
	}
	c.render(w, r, status, page{Title: c.locale(r).text(title), View: view, Message: msg})
}

func browserDevice(ua string) string {
	browser, osName := "Web", ""
	for _, name := range []string{"Edg", "Firefox", "Chrome", "Safari"} {
		if strings.Contains(ua, name+"/") {
			browser = name
			break
		}
	}
	if browser == "Edg" {
		browser = "Edge"
	}
	for _, name := range []string{"iPhone", "iPad", "Android", "Windows", "Macintosh", "Linux"} {
		if strings.Contains(ua, name) {
			osName = " · " + name
			break
		}
	}
	return browser + osName
}

func (c *console) finishLogin(w http.ResponseWriter, r *http.Request, session auth.Session) {
	http.SetCookie(w, c.cookie(session.AccessToken, session.ExpiresAt))
	destination := "/libraries"
	if cookie, err := r.Cookie("filecloud_link_return"); err == nil {
		http.SetCookie(w, &http.Cookie{Name: cookie.Name, Path: "/login", MaxAge: -1, Secure: c.origin.Secure(), HttpOnly: true, SameSite: http.SameSiteLaxMode})
		raw, _ := url.QueryUnescape(cookie.Value)
		if u, err := url.ParseRequestURI(raw); err == nil && strings.HasPrefix(u.Path, "/libraries/") && strings.HasSuffix(u.Path, "/link") && strings.Count(u.Path, "/") == 3 {
			destination = u.RequestURI()
		}
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}
func (c *console) logout(w http.ResponseWriter, r *http.Request, who identity) {
	cookie, _ := r.Cookie(auth.BrowserCookieName)
	if err := c.Sessions.LogoutBrowser(r.Context(), cookie.Value); err != nil {
		c.httpError(w, r, "注销未完成，请重试", 503)
		return
	}
	c.clearCookie(w)
	http.Redirect(w, r, "/login", 303)
}
