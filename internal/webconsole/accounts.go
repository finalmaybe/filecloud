package webconsole

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/storage"
)

func (c *console) accounts(w http.ResponseWriter, r *http.Request, who identity) {
	msg := ""
	switch r.URL.Query().Get("done") {
	case "create":
		msg = "账号已创建。"
	case "reset":
		msg = "密码已重置，目标账号的已有会话均已撤销。"
	case "clear-totp":
		msg = "TOTP 已清除，目标账号的已有会话均已撤销。"
	case "delete":
		msg = "账号及其资料库已删除。"
	}
	c.showAccounts(w, r, who, http.StatusOK, msg)
}

func (c *console) showAccounts(w http.ResponseWriter, r *http.Request, who identity, status int, msg string) {
	accounts, err := c.Store.ListAccounts(r.Context())
	if err != nil {
		c.problem(w, r, who, err)
		return
	}
	data := struct {
		Accounts         []storage.AccountSummary
		Admins           map[string]bool
		ActorID          string
		ActorUsername    string
		ActorTOTPEnabled bool
		Failed           bool
	}{Accounts: accounts, Admins: c.admins, ActorID: who.user, ActorUsername: who.Username, Failed: status >= 400}
	for _, account := range accounts {
		if account.ID == who.user {
			data.ActorTOTPEnabled = account.TOTPEnabled
			break
		}
	}
	c.show(w, r, who, status, c.locale(r).text("账号管理"), "accounts", data, msg)
}

func (c *console) clearAccountTOTP(w http.ResponseWriter, r *http.Request, who identity) {
	id := r.PathValue("account")
	if id == who.user {
		c.showAccounts(w, r, who, http.StatusForbidden, "不能在账号管理中清除自己的 TOTP。")
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		c.showAccounts(w, r, who, http.StatusBadRequest, "请先线下核实用户身份，再确认清除 TOTP。")
		return
	}
	cookie, _ := r.Cookie(auth.BrowserCookieName) // The admin wrapper authenticated this cookie.
	err := c.Sessions.ClearAccountTOTP(r.Context(), who.user, cookie.Value, id,
		r.PostForm.Get("current_password"), r.PostForm.Get("totp_code"), r.RemoteAddr)
	switch {
	case err == nil:
		http.Redirect(w, r, "/accounts?done=clear-totp", http.StatusSeeOther)
	case errors.Is(err, storage.ErrUserNotFound):
		c.showAccounts(w, r, who, http.StatusNotFound, "目标账号不存在。")
	case errors.Is(err, storage.ErrTOTPNotEnabled):
		c.showAccounts(w, r, who, http.StatusConflict, "目标账号未开启两步验证，未撤销任何会话。")
	case errors.Is(err, storage.ErrSessionNotFound):
		c.httpError(w, r, "请重新登录", http.StatusUnauthorized)
	default:
		status, message := securityChangeError(w, err)
		c.showAccounts(w, r, who, status, message)
	}
}

func (c *console) deleteAccount(w http.ResponseWriter, r *http.Request, who identity) {
	id := r.PathValue("account")
	if c.admins[id] {
		c.showAccounts(w, r, who, http.StatusForbidden, "不能删除管理员账号。")
		return
	}
	count, err := strconv.Atoi(r.PostForm.Get("libraries"))
	if r.PostForm.Get("confirm") != "yes" || err != nil || count < 0 {
		c.showAccounts(w, r, who, http.StatusBadRequest, "请先核对账号和资料库数量，再确认删除。")
		return
	}
	switch err := c.Store.DeleteAccount(r.Context(), id, count); {
	case errors.Is(err, storage.ErrAccountChanged), errors.Is(err, storage.ErrUserNotFound):
		c.showAccounts(w, r, who, http.StatusConflict, "账号已不存在或资料库数量已变化，请重新核对列表。")
	case errors.Is(err, storage.ErrAccountCleanup):
		c.showAccounts(w, r, who, http.StatusInternalServerError, "账号已删除，部分文件尚未清理。请检查存储权限并运行离线 GC。")
	case err != nil:
		c.problem(w, r, who, err)
	default:
		http.Redirect(w, r, "/accounts?done=delete", http.StatusSeeOther)
	}
}

func (c *console) saveAccount(w http.ResponseWriter, r *http.Request, who identity) {
	create := r.URL.Path == "/accounts/create"
	inlineReset := !create && r.Header.Get("Accept") == "text/plain"
	if !create && r.PostForm.Get("confirm") != "yes" {
		c.httpError(w, r, "请先核对账号并确认重置密码。", http.StatusBadRequest)
		return
	}
	var targetID string
	if !create {
		targetID = r.PostForm.Get("id")
		if targetID == "" {
			c.httpError(w, r, "请先核对账号并确认重置密码。", http.StatusBadRequest)
			return
		}
	}
	err := c.Sessions.SetAccountPassword(r.Context(), r.PostForm.Get("username"), r.PostForm.Get("password"), r.RemoteAddr, targetID)
	if err != nil {
		code, msg := 503, "操作未完成，请稍后再试。"
		switch {
		case errors.Is(err, auth.ErrInvalidLogin):
			code, msg = 400, "登录用户名须为 1–128 个字符。"
		case errors.Is(err, auth.ErrInvalidNewPassword):
			code, msg = 400, "新密码须为 6–18 个字符。"
		case errors.Is(err, auth.ErrKDFBusy):
			code, msg = 429, "服务繁忙，请稍后重试。"
			w.Header().Set("Retry-After", "1")
		case errors.Is(err, storage.ErrUsernameExists):
			code, msg = 409, "用户名已存在。"
		case errors.Is(err, storage.ErrUserNotFound):
			code, msg = 404, "目标账号不存在。"
		}
		if inlineReset {
			c.httpError(w, r, msg, code)
		} else {
			c.showAccounts(w, r, who, code, msg)
		}
		return
	}
	if inlineReset {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	done := "reset"
	if create {
		done = "create"
	}
	http.Redirect(w, r, "/accounts?done="+done, 303)
}
