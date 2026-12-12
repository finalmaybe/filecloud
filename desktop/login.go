package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

type desktopPendingLogin struct {
	server, username, device, ticket string
}

type desktopLoginSession struct{ UserId, AccessToken string }

// StartLogin returns true only if the server requires a separate authenticator code.
func (s *Workspace) StartLogin(server, username, password, device string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	s.pendingLogin = desktopPendingLogin{}
	if s.closed.Load() || s.active.LogoutPending {
		return false, errors.New("请先完成退出账号。")
	}
	server = strings.ToLower(strings.TrimRight(strings.TrimSpace(server), "/"))
	if s.active.UserID != "" && server != s.active.Server {
		return false, errors.New("更换服务前请先退出当前账号。")
	}
	var reply struct {
		Session      desktopLoginSession
		PendingLogin string
	}
	if err := s.query(&reply, password, "login-start", "--server", server, "--username", username, "--device-name", device, "--password-stdin"); err != nil {
		switch {
		case errors.Is(err, commandError("auth_required")):
			err = commandError("login_credentials")
		case errors.Is(err, commandError("totp_required")):
			// An older server ignores the opt-in header; password-only accounts still work.
			err = commandError("login_server_upgrade")
		}
		return false, err
	}
	if reply.PendingLogin != "" {
		s.pendingLogin = desktopPendingLogin{server: server, username: username, device: device, ticket: reply.PendingLogin}
		return true, nil
	}
	return false, s.finishLogin(server, username, device, reply.Session)
}

func (s *Workspace) CompleteLogin(code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	pending := s.pendingLogin
	if pending.ticket == "" || s.closed.Load() || s.active.LogoutPending {
		return commandError("login_expired")
	}
	body, err := json.Marshal(struct{ PendingLogin, TOTPCode string }{pending.ticket, code})
	if err != nil {
		return err
	}
	defer clear(body)
	var reply struct{ Session desktopLoginSession }
	if err := s.query(&reply, string(body), "login-totp", "--server", pending.server); err != nil {
		if errors.Is(err, commandError("login_expired")) {
			s.pendingLogin = desktopPendingLogin{}
		}
		return err
	}
	s.pendingLogin = desktopPendingLogin{}
	return s.finishLogin(pending.server, pending.username, pending.device, reply.Session)
}

func (s *Workspace) CancelLogin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingLogin = desktopPendingLogin{}
}

func (s *Workspace) finishLogin(server, username, device string, session desktopLoginSession) error {
	if session.UserId == "" || session.AccessToken == "" {
		return errSession
	}
	if s.active.UserID != "" && s.active.UserID != session.UserId {
		_ = s.query(nil, session.AccessToken, "logout", "--server", server, "--token-stdin")
		return errors.New("更换账号前请先退出当前账号。")
	}
	s.active = account{Server: server, UserID: session.UserId}
	if err := s.loadProfile(); err != nil {
		return err
	}
	if err := saveJSON(filepath.Join(s.root, "account.json"), s.active); err != nil {
		return err
	}
	s.data.Username, s.data.DeviceName = username, device
	s.token = session.AccessToken
	s.notice = ""
	if err := keyring.Set(secretService, s.active.key(), s.token); err != nil {
		s.notice = "系统凭据库不可用，本次会话仅保存在内存中。"
	}
	if err := s.save(); err != nil {
		return err
	}
	var warnings []string
	if s.notice != "" {
		warnings = append(warnings, s.notice)
	}
	if err := s.loadBindings(); err != nil {
		warnings = append(warnings, "已登录，本地绑定暂时无法读取。请刷新资料库。")
	} else {
		warnings = append(warnings, s.refreshLoginBindings()...)
	}
	s.publish()
	if err := s.catalog(false); err != nil {
		warnings = append(warnings, "已登录，资料库列表暂时无法加载。请刷新资料库。")
	}
	s.notice = strings.Join(warnings, " ")
	return nil
}

// finishLogin holds the workspace lock. Only the independent CLI calls run in
// parallel; the scheduler starts after all results have been collected.
func (s *Workspace) refreshLoginBindings() []string {
	var pending []library
	for _, b := range s.bound {
		if b.Phase == "bound" {
			pending = append(pending, b)
		}
	}
	failed := make([]bool, len(pending))
	var workers sync.WaitGroup
	jobs := make(chan int)
	for range min(4, len(pending)) {
		workers.Go(func() {
			for i := range jobs {
				failed[i] = s.requestBindingRefresh(pending[i]) != nil
			}
		})
	}
	for i := range pending {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	var warnings []string
	for i, b := range pending {
		if failed[i] {
			warnings = append(warnings, b.Worktree+" 的绑定凭据未更新，请检查目录和连接后在资料库设置中重试。")
		}
	}
	return warnings
}
