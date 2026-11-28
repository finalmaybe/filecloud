package webconsole

import (
	"errors"
	"net/http"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

type userSettingsPage struct {
	Username string
	Language storage.WebLanguagePreference
	Failed   bool
}

func (c *console) userSettings(w http.ResponseWriter, r *http.Request, who identity) {
	message := ""
	switch r.URL.Query().Get("saved") {
	case "1":
		message = "语言设置已保存。"
	case "username":
		message = "登录用户名已修改。"
	case "avatar":
		message = "头像已更新。"
	}
	c.showUserSettings(w, r, who, http.StatusOK, message)
}

func (c *console) showUserSettings(w http.ResponseWriter, r *http.Request, who identity, status int, message string) {
	data := userSettingsPage{Username: who.Username, Language: who.Language, Failed: status >= 400}
	c.show(w, r, who, status, c.locale(r).text("用户设置"), "user-settings", data, message)
}

func (c *console) setUserLanguage(w http.ResponseWriter, r *http.Request, who identity) {
	pref := storage.WebLanguagePreference(r.PostForm.Get("language"))
	switch err := c.Store.SetWebLanguagePreference(r.Context(), who.user, pref); {
	case errors.Is(err, storage.ErrInvalidWebLanguagePreference):
		c.showUserSettings(w, r, who, http.StatusBadRequest, "请选择有效的语言。")
	case err != nil:
		c.problem(w, r, who, err)
	default:
		http.Redirect(w, r, "/user-settings?saved=1", http.StatusSeeOther)
	}
}

func (c *console) setUsername(w http.ResponseWriter, r *http.Request, who identity) {
	// The next server start resolves --web-admin-user by username, not by ID.
	if who.admin {
		c.showUserSettings(w, r, who, http.StatusForbidden, "此账号由服务器启动参数 --web-admin-user 按用户名授权，不能在网页中修改登录用户名。")
		return
	}
	username, err := auth.ValidateUsername(r.PostForm.Get("username"))
	if err != nil {
		c.showUserSettings(w, r, who, http.StatusBadRequest, "登录用户名须为 1–128 个字符。")
		return
	}
	switch err := c.Store.RenameUser(r.Context(), who.user, username, time.Now()); {
	case errors.Is(err, storage.ErrUsernameExists):
		c.showUserSettings(w, r, who, http.StatusConflict, "用户名已存在。")
	case err != nil:
		c.problem(w, r, who, err)
	default:
		http.Redirect(w, r, "/user-settings?saved=username", http.StatusSeeOther)
	}
}

func (c *console) changePassword(w http.ResponseWriter, r *http.Request, who identity) {
	err := c.Sessions.ChangeAccountPassword(r.Context(), who.user, r.PostForm.Get("current_password"),
		r.PostForm.Get("new_password"), r.PostForm.Get("confirm_password"), r.RemoteAddr)
	if err == nil {
		c.clearCookie(w)
		http.Redirect(w, r, "/login?done="+passwordChangedLoginResult, http.StatusSeeOther)
		return
	}
	status, message := http.StatusServiceUnavailable, "操作未完成，请稍后再试。"
	switch {
	case errors.Is(err, auth.ErrInvalidNewPassword):
		status, message = http.StatusBadRequest, "新密码须为 6–18 个字符。"
	case errors.Is(err, auth.ErrInvalidCurrentPassword):
		status, message = http.StatusBadRequest, "当前密码须为 1–1024 字节。"
	case errors.Is(err, auth.ErrPasswordMismatch):
		status, message = http.StatusBadRequest, "两次输入的新密码不一致。"
	case errors.Is(err, auth.ErrCredentials):
		status, message = http.StatusBadRequest, "当前密码不正确。"
	case errors.Is(err, auth.ErrKDFBusy):
		status, message = http.StatusTooManyRequests, "服务繁忙，请稍后重试。"
		w.Header().Set("Retry-After", "1")
	case errors.Is(err, storage.ErrPasswordChanged), errors.Is(err, storage.ErrUserNotFound):
		status, message = http.StatusConflict, "账号状态已变化，请重新登录。"
	}
	c.showUserSettings(w, r, who, status, message)
}
