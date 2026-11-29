package webconsole

import (
	"context"
	"errors"
	"net/http"
	"strconv"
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
	}
	c.render(w, r, http.StatusOK, page{Title: c.locale(r).text("账号登录"), View: "login", Data: c.locale(r).text(notice)})
}

func (c *console) login(w http.ResponseWriter, r *http.Request) {
	session, err := c.Sessions.LoginBrowser(r.Context(), r.PostForm.Get("username"), r.PostForm.Get("password"), r.PostForm.Get("totp_code"), r.RemoteAddr)
	if err != nil {
		status, msg := 503, "登录服务暂不可用"
		switch {
		case errors.Is(err, auth.ErrInvalidLogin):
			status, msg = 400, "请检查用户名和密码格式"
		case errors.Is(err, auth.ErrCredentials):
			status, msg = 401, "用户名或密码错误"
		case errors.Is(err, auth.ErrTOTPCode):
			status, msg = 401, "请输入认证器中新的 6 位验证码。"
		case errors.Is(err, storage.ErrTOTPLimit):
			status, msg = 429, "验证码尝试次数过多，请在 5 分钟后重试。"
			w.Header().Set("Retry-After", strconv.Itoa(int(storage.TOTPAttemptWindow.Seconds())))
		case errors.Is(err, auth.ErrKDFBusy):
			status, msg = 429, "登录繁忙，请稍后再试"
			w.Header().Set("Retry-After", "1")
		}
		c.render(w, r, status, page{Title: c.locale(r).text("账号登录"), View: "login", Message: msg})
		return
	}
	http.SetCookie(w, c.cookie(session.AccessToken, session.ExpiresAt))
	http.Redirect(w, r, "/libraries", 303)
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
