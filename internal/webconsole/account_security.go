package webconsole

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

type accountSecurityPage struct {
	Username, SetupKey string
	Enabled, Pending   bool
}

func (c *console) accountSecurity(w http.ResponseWriter, r *http.Request, who identity) {
	c.showAccountSecurity(w, r, who, http.StatusOK, "", "")
}

func (c *console) showAccountSecurity(w http.ResponseWriter, r *http.Request, who identity, status int, message, setupKey string) {
	enabled, pending, err := c.Sessions.TOTPStatus(r.Context(), who.user)
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	if !pending || enabled {
		setupKey = ""
	}
	data := accountSecurityPage{Username: who.Username, SetupKey: setupKey, Enabled: enabled, Pending: pending}
	c.show(w, r, who, status, c.locale(r).text("账号安全"), "account-security", data, message)
}

func (c *console) changePassword(w http.ResponseWriter, r *http.Request, who identity) {
	err := c.Sessions.ChangeAccountPassword(r.Context(), who.user, r.PostForm.Get("current_password"),
		r.PostForm.Get("new_password"), r.PostForm.Get("confirm_password"), r.RemoteAddr)
	if err != nil {
		c.accountSecurityError(w, r, who, err)
		return
	}
	c.completeSecurityChange(w, r, passwordChangedLoginResult)
}

func (c *console) prepareTOTP(w http.ResponseWriter, r *http.Request, who identity) {
	key, err := c.Sessions.PrepareTOTP(r.Context(), who.user, r.PostForm.Get("current_password"), r.RemoteAddr)
	if err != nil {
		c.accountSecurityError(w, r, who, err)
		return
	}
	c.showAccountSecurity(w, r, who, http.StatusOK, "", key)
}

func (c *console) changeTOTP(enable bool) privatePage {
	return func(w http.ResponseWriter, r *http.Request, who identity) {
		err := c.Sessions.ChangeTOTP(r.Context(), who.user, r.PostForm.Get("current_password"), r.PostForm.Get("totp_code"), r.RemoteAddr, enable)
		if err != nil {
			c.accountSecurityError(w, r, who, err)
			return
		}
		if enable {
			c.completeSecurityChange(w, r, totpEnabledLoginResult)
		} else {
			c.completeSecurityChange(w, r, totpDisabledLoginResult)
		}
	}
}

func (c *console) completeSecurityChange(w http.ResponseWriter, r *http.Request, result string) {
	c.clearCookie(w)
	http.Redirect(w, r, "/login?done="+result, http.StatusSeeOther)
}

func (c *console) accountSecurityError(w http.ResponseWriter, r *http.Request, who identity, err error) {
	status, message := securityChangeError(w, err)
	c.showAccountSecurity(w, r, who, status, message, "")
}

func securityChangeError(w http.ResponseWriter, err error) (status int, message string) {
	status, message = http.StatusServiceUnavailable, "操作未完成，请稍后再试。"
	switch {
	case errors.Is(err, auth.ErrInvalidNewPassword):
		status, message = http.StatusBadRequest, "新密码须为 6–18 个字符。"
	case errors.Is(err, auth.ErrInvalidCurrentPassword):
		status, message = http.StatusBadRequest, "当前密码须为 1–1024 字节。"
	case errors.Is(err, auth.ErrPasswordMismatch):
		status, message = http.StatusBadRequest, "两次输入的新密码不一致。"
	case errors.Is(err, auth.ErrCredentials):
		status, message = http.StatusBadRequest, "当前密码不正确。"
	case errors.Is(err, auth.ErrTOTPCode):
		status, message = http.StatusBadRequest, "请输入认证器中新的 6 位验证码。"
	case errors.Is(err, storage.ErrTOTPLimit):
		status, message = http.StatusTooManyRequests, "验证码尝试次数过多，请在 5 分钟后重试。"
		w.Header().Set("Retry-After", strconv.Itoa(int(storage.TOTPAttemptWindow.Seconds())))
	case errors.Is(err, auth.ErrKDFBusy):
		status, message = http.StatusTooManyRequests, "服务繁忙，请稍后重试。"
		w.Header().Set("Retry-After", "1")
	case errors.Is(err, storage.ErrTOTPState):
		status, message = http.StatusConflict, "两步验证设置已变化或过期，请检查后重试。"
	case errors.Is(err, storage.ErrPasswordChanged), errors.Is(err, storage.ErrUserNotFound):
		status, message = http.StatusConflict, "账号状态已变化，请重新登录。"
	}
	return status, message
}
