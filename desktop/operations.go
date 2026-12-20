package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

func (s *Workspace) PickDirectory(id string) (string, error) {
	s.mu.Lock()
	s.selectionID = ""
	owner := s.active
	if s.locked() || s.token == "" {
		s.mu.Unlock()
		return "", errSession
	}
	if _, ok := s.data.Names[id]; !ok || s.bound[id].Phase != "" {
		s.mu.Unlock()
		return "", errBinding
	}
	s.mu.Unlock()
	path, err := s.pick()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() || owner != s.active {
		return "", errSession
	}
	if err != nil || path == "" {
		return "", err
	}
	s.selectionID = id
	s.selection = choice{Worktree: path}
	return path, nil
}
func (s *Workspace) Bind(id, path string, confirmLocal bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() || s.token == "" {
		return errSession
	}
	if id != s.selectionID || path != s.selection.Worktree || path == "" {
		return errors.New("请重新选择工作目录。")
	}
	if s.selection.MergeCandidate != "" && !confirmLocal {
		return errors.New("请先确认和已有文件夹同步。")
	}
	s.selectionID = ""
	s.selection.Import = confirmLocal && s.selection.MergeCandidate == ""
	s.data.Intents[id] = s.selection
	if err := s.save(); err != nil {
		return err
	}
	return s.bind(id, s.data.Intents[id], s.data.Device)
}
func (s *Workspace) RetryBinding(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() || s.token == "" {
		return errSession
	}
	if b := s.bound[id]; b.Phase == "bound" {
		return s.refreshBinding(b)
	}
	c, ok := s.data.Intents[id]
	if !ok {
		return errBinding
	}
	return s.bind(id, c, s.data.Device)
}

func (s *Workspace) requestBindingRefresh(b library) error {
	args := append(s.bindArgs(b.LibraryId, b.Worktree, b.DeviceId), "--refresh-only")
	return s.queryLibrary(b.LibraryId, nil, s.token, args...)
}

func (s *Workspace) refreshBinding(b library) error {
	if err := s.requestBindingRefresh(b); err != nil {
		return err
	}
	delete(s.due, b.LibraryId)
	if s.problems[b.LibraryId] == "auth_required" {
		delete(s.problems, b.LibraryId)
	}
	return nil
}

func (s *Workspace) bindArgs(id, path, device string) []string {
	return []string{"library", "bind", "--server", s.active.Server, "--library-id", id, "--device-id", device, "--client-dir", s.clientDir(), "--worktree", path, "--token-stdin"}
}
func (s *Workspace) bind(id string, c choice, device string) error {
	args := s.bindArgs(id, c.Worktree, device)
	if c.MergeCandidate != "" {
		args = append(args, "--merge-existing", c.MergeCandidate)
	}
	if c.Import {
		args = append(args, "--import-local")
	}
	if err := s.queryLibrary(id, nil, s.token, args...); err != nil {
		if c.MergeCandidate != "" {
			delete(s.data.Intents, id)
			if saveErr := s.save(); saveErr != nil {
				return saveErr
			}
		}
		_ = s.loadBindings()
		if code, ok := err.(commandError); ok && code != "unknown" {
			return err
		}
		return errors.New("同步设置未完成。请检查文件夹和登录状态，然后重试。")
	}
	delete(s.data.Intents, id)
	delete(s.problems, id)
	delete(s.due, id)
	if err := s.loadBindings(); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if c.MergeCandidate != "" {
		return s.syncOne(id, "")
	}
	return nil
}
func (s *Workspace) OpenWorktree(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.bound[id]
	if s.locked() || b.Phase != "bound" {
		return errBinding
	}
	if stat, err := os.Stat(b.Worktree); err != nil || !stat.IsDir() {
		return errors.New("工作目录不可用。")
	}
	return s.open(b.Worktree)
}
func (s *Workspace) Unbind(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() {
		return errSession
	}
	b := s.bound[id]
	if b.Phase != "bound" {
		return errBinding
	}
	if err := s.query(nil, "", "library", "unbind", "--if-idle", "--client-dir", s.clientDir(), "--worktree", b.Worktree); err != nil {
		return errors.New("解除同步未完成；请先处理未完成的任务。")
	}
	if w := s.watches[id]; w != nil {
		w.stop()
		delete(s.watches, id)
	}
	delete(s.bound, id)
	delete(s.states, id)
	delete(s.problems, id)
	delete(s.data.Paused, id)
	delete(s.data.LastSuccess, id)
	delete(s.data.Conflicts, id)
	delete(s.data.Intents, id)
	s.review = nil
	return s.save()
}
func (s *Workspace) SetPaused(id string, paused bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() || s.bound[id].Phase != "bound" {
		return errBinding
	}
	return s.savePaused([]string{id}, paused)
}
func (s *Workspace) ReviewDeletion(id string) (*Review, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() || s.bound[id].Phase != "bound" {
		return nil, errBinding
	}
	return s.reviewDeletion(id)
}
func (s *Workspace) reviewDeletion(id string) (*Review, error) {
	st, err := s.readStatus(s.bound[id])
	if err != nil {
		return nil, err
	}
	s.review = nil
	if st.Pending != "delete-confirmation" || st.Confirmation == nil || st.Deletion == nil {
		return nil, errors.New("删除候选已变化，请重新查看状态。")
	}
	v := Review{id, st.Worktree, st.Confirmation.CandidatePrefix, st.Deletion.Deleted, st.Deletion.Tracked, st.Deletion.UndoStarted}
	s.review = &v
	return &v, nil
}

type DeletionPage struct {
	Paths      []string
	NextOffset int64
}

func (s *Workspace) DeletionPaths(v Review, offset int64) (DeletionPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() || s.review == nil || *s.review != v {
		return DeletionPage{}, commandError("stale_candidate")
	}
	var result struct{ DeletionPage DeletionPage }
	err := s.queryLibrary(v.ID, &result, "", "library", "status", "--client-dir", s.clientDir(), "--worktree", v.Worktree,
		"--deletion-paths", v.Candidate, "--offset", strconv.FormatInt(offset, 10))
	return result.DeletionPage, err
}

func (s *Workspace) CancelReview() { s.mu.Lock(); defer s.mu.Unlock(); s.review = nil }

func (s *Workspace) UndoDeletion(v Review) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() || s.review == nil || *s.review != v {
		return commandError("stale_candidate")
	}
	s.review = nil
	b := s.bound[v.ID]
	s.running = v.ID
	s.scanDone = false
	s.publish()
	defer func() { s.running = "" }()
	err := s.queryLibrary(v.ID, nil, "", "library", "undo-deletion", "--client-dir", s.clientDir(), "--worktree", b.Worktree, "--candidate", v.Candidate)
	_, statusErr := s.readStatus(b)
	if err != nil {
		return err
	}
	return statusErr
}

func (s *Workspace) ConfirmDeletion(v Review) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.publish()
	if s.locked() || s.review == nil || *s.review != v {
		return commandError("stale_candidate")
	}
	current, err := s.reviewDeletion(v.ID)
	s.review = nil
	if err != nil || *current != v {
		return commandError("stale_candidate")
	}
	return s.syncOne(v.ID, v.Candidate)
}
func (s *Workspace) RequestSync(id string) error {
	if !s.mu.TryLock() {
		return errors.New("已有操作正在进行。")
	}
	defer s.mu.Unlock()
	if s.locked() || s.bound[id].Phase != "bound" {
		return errBinding
	}
	return s.syncOne(id, "")
}
func (s *Workspace) syncOne(id, prefix string) error {
	b := s.bound[id]
	st, err := s.readStatus(b)
	if err != nil {
		s.publish()
		return err
	}
	if prefix == "" && st.Pending == "restore-confirmation" {
		s.publish()
		return errors.New("此资料库需要先核对待办。")
	}
	// Consume hints before the scan so edits arriving during sync survive this round.
	var changes []string
	if w := s.watches[id]; w != nil {
		changes = w.takeChanges()
		w.remoteHead.Store(nil)
	}
	s.running = id
	s.scanDone = false
	s.progress = SyncProgress{}
	delete(s.problemPaths, id)
	s.publish()
	defer func() { s.running = ""; s.progress = SyncProgress{}; s.publish() }()
	args := []string{"library", "sync", "--output=jsonl", "--progress", "--conflict-paths", "--file-changes", "--client-dir", s.clientDir(), "--worktree", b.Worktree}
	if prefix != "" {
		args = append(args, "--confirm-delete", prefix)
	}
	if len(changes) > 0 {
		args = append(args, "--changed-paths-stdin")
	}
	cmd := s.cliCommand(id, args...)
	if len(changes) > 0 {
		data, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		cmd.Stdin = bytes.NewReader(data)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	runErr := cmd.Start()
	var result, code string
	var scanned, conflictAdded bool
	var files []Activity
	if runErr == nil {
		dec := json.NewDecoder(stdout)
		for {
			var msg struct {
				Type, Outcome, Code, Source, Target, Direction, Change string
				SyncProgress
			}
			err := dec.Decode(&msg)
			if err == io.EOF {
				break
			}
			if err != nil || result != "" {
				result = ""
				break
			}
			switch msg.Type {
			case "conflict_saved":
				item := Conflict{msg.Source, msg.Target}
				if !slices.Contains(s.data.Conflicts[id], item) {
					s.data.Conflicts[id] = append(s.data.Conflicts[id], item)
					conflictAdded = true
					s.activity(id, "conflict_saved", time.Now())
				}
			case "file_changed":
				if len(files) < maxDesktopActivity && validFileActivity(msg.Direction, msg.Change, msg.Path) {
					files = append(files, Activity{LibraryID: id, Kind: msg.Type, Path: msg.Path, Direction: msg.Direction, Change: msg.Change})
				}
			case "progress":
				s.progress = msg.SyncProgress
				s.publish()
			case "scan_completed":
				scanned = true
				s.scanDone = true
				s.publish()
			case "result":
				result, code = msg.Outcome, msg.Code
			}
		}
		stdout.Close()
		runErr = cmd.Wait()
	}
	switch {
	case runErr == nil && (result == "ok" || result == "no_change"):
		code = ""
	case result == "needs_confirmation":
		code = "delete_confirmation"
	case result != "failed" || code == "":
		code = "interrupted"
	}
	now := time.Now()
	if w := s.watches[id]; w != nil {
		w.lastUnchanged = time.Time{}
		if code == "" && result == "no_change" {
			w.lastUnchanged = now
		}
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	old := s.problems[id]
	s.problems[id] = code
	if code != "" && code != "head_advanced" && s.progress.Path != "" {
		if s.problemPaths == nil {
			s.problemPaths = make(map[string]string)
		}
		s.problemPaths[id] = s.progress.Path
	}
	delay := fallbackSyncInterval
	switch code {
	case "":
		s.data.LastSuccess[id] = stamp
	case "head_advanced":
		// The pinned version is on disk. Queue a fresh round even if the
		// notification was already consumed, without reusing any approval.
		delete(s.problems, id)
		delay = 0
	case "offline", "retry_later":
		delay = max(delay, min(5*time.Minute, 2*s.delays[id]))
	}
	s.delays[id] = delay
	s.due[id] = now.Add(delay)
	lastUnchanged := false
	if result == "no_change" {
		for i := len(s.data.Activity) - 1; i >= 0; i-- {
			if a := s.data.Activity[i]; a.LibraryID == id {
				lastUnchanged = a.Kind == "no_change"
				break
			}
		}
	}
	if !lastUnchanged && (code == "" || old != code) {
		if scanned && result != "no_change" {
			s.activity(id, "scan_completed", now)
		}
		switch {
		case code == "" && result == "ok", code == "head_advanced":
			for _, file := range files {
				file.Time = stamp
				s.appendActivity(file)
			}
			if code == "" {
				s.activity(id, "completed", now)
			}
		case code == "":
			s.activity(id, "no_change", now)
		default:
			s.activity(id, code, now)
		}
	}
	if err := s.save(); err != nil {
		return err
	}
	_, statusErr := s.readStatus(b)
	if !s.data.MuteIssues && s.notify != nil && (conflictAdded || code != old && (code == "delete_confirmation" || code == "auth_required")) {
		s.notify(id)
	}
	if code != "" {
		return errors.New(code)
	}
	if code == "" && result == "ok" && s.data.NotifyDone && s.notify != nil {
		s.notify("")
	}
	return statusErr
}
func validFileActivity(direction, change, path string) bool {
	return (direction == "upload" || direction == "download") &&
		(change == "added" || change == "updated" || change == "deleted") &&
		path != "." && object.ValidPath(path)
}

func (s *Workspace) activity(id, kind string, t time.Time) {
	s.appendActivity(Activity{Time: t.UTC().Format(time.RFC3339Nano), LibraryID: id, Kind: kind})
}
func (s *Workspace) appendActivity(a Activity) {
	s.data.Activity = append(s.data.Activity, a)
	if len(s.data.Activity) > maxDesktopActivity {
		s.data.Activity = s.data.Activity[len(s.data.Activity)-maxDesktopActivity:]
	}
}
func (s *Workspace) tick(ctx context.Context, now time.Time) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	if !s.locked() && ctx.Err() == nil {
		for id, b := range s.bound {
			if b.Phase == "bound" && !s.data.Paused[id] && s.problems[id] == "status_unavailable" && !s.due[id].After(now) {
				s.due[id] = now.Add(fallbackSyncInterval)
				if _, err := s.readStatus(b); err == nil {
					delete(s.due, id)
					s.publish()
				}
			}
		}
	}
	s.updateWatches(ctx)
	var next string
	for id, w := range s.watches {
		changed := w.changed(now, s.states[id].SyncBase)
		if !s.due[id].IsZero() && !changed && w.localAt.Load() == 0 && s.problems[id] == "" && w.localReady.Load() && w.remoteReady.Load() && now.Before(w.lastUnchanged.Add(idleVerificationInterval)) {
			continue
		}
		if s.due[id].After(now) && (s.problems[id] != "" || !changed) {
			continue
		}
		if next == "" || s.due[id].Before(s.due[next]) {
			next = id
		}
	}
	if next != "" {
		_ = s.syncOne(next, "")
	}
}

type Commit struct {
	CommitId, CreatedAt, Message, DeviceId string
	Parents                                []string
}
type HistoryPage struct {
	Commits       []Commit
	NextPageToken string
}

func (s *Workspace) History(id, cursor string) (HistoryPage, error) {
	p := s.readSnapshot()
	if s.closed.Load() || p.clientDir == "" {
		return HistoryPage{}, errBinding
	}
	for _, b := range p.view.Libraries {
		if b.ID == id && b.Phase == "bound" {
			var page HistoryPage
			err := s.query(&page, "", "library", "history", "list", "--client-dir", p.clientDir, "--worktree", b.Worktree, "--output=json", "--page-size", "30", "--page-token", cursor)
			return page, err
		}
	}
	return HistoryPage{}, errBinding
}
