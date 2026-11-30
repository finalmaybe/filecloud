package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/mingming-cn/filecloud/internal/syncignore"
)

func (s *Workspace) selectionFile(id string) string {
	return filepath.Join(s.profileDir(), fmt.Sprintf("selection-%x.json", sha256.Sum256([]byte(id))))
}

func (s *Workspace) selectionAvailable(id string) bool {
	_, known := s.data.Names[id]
	return !s.locked() && (known || s.bound[id].Phase == "bound")
}

func (s *Workspace) SyncSelection(id string) (syncignore.Selection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.selectionAvailable(id) {
		return syncignore.Selection{}, errBinding
	}
	return syncignore.LoadSelection(s.selectionFile(id))
}

func (s *Workspace) SetSyncSelection(id string, selection syncignore.Selection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.selectionAvailable(id) {
		return errBinding
	}
	if err := selection.Validate(); err != nil {
		return err
	}
	if err := saveJSON(s.selectionFile(id), selection); err != nil {
		return errors.New("无法保存此资料库的同步范围，请检查配置目录的写入权限。")
	}
	if s.review != nil && s.review.ID == id {
		s.review = nil
	}
	if s.selectionID == id {
		s.selection.MergeCandidate = ""
	}
	delete(s.due, id)
	return nil
}
