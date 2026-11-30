package syncignore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mingming-cn/filecloud/internal/object"
)

const SelectionEnv = "FILECLOUD_SYNC_SELECTION_FILE"

// Selection applies the nearest explicit path choice, falling back to Default at the root.
type Selection struct {
	Default bool
	Paths   map[string]bool
}

func (s Selection) Validate() error {
	for path := range s.Paths {
		if path == "." || !object.ValidPath(path) {
			return fmt.Errorf("无效的选择性同步相对路径：%q。", path)
		}
	}
	return nil
}

// Selected reports whether a path itself participates. A nil selection selects everything.
func (s *Selection) Selected(path string) bool {
	if s == nil {
		return true
	}
	for path != "" {
		if selected, ok := s.Paths[path]; ok {
			return selected
		}
		if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
			path = path[:slash]
		} else {
			break
		}
	}
	return s.Default
}

// LoadSelection selects everything if the per-library file was not specified or does not exist.
func LoadSelection(filename string) (Selection, error) {
	if filename == "" {
		return Selection{Default: true}, nil
	}
	data, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return Selection{Default: true}, nil
	}
	if err != nil {
		return Selection{}, errors.New("无法读取选择性同步配置，请检查配置文件权限。")
	}
	var selection *Selection
	if err := json.Unmarshal(data, &selection); err != nil || selection == nil {
		return Selection{}, errors.New("选择性同步配置文件格式有误。")
	}
	return *selection, selection.Validate()
}
