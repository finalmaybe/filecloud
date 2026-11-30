package clientapp

import (
	"slices"

	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/syncignore"
)

const maxSyncFileChanges = 200

type syncFileChange struct {
	Direction string `json:"direction"`
	Change    string `json:"change"`
	Path      string `json:"path"`
}

func syncFilesByPath(paths []checkoutPath) map[string]checkoutPath {
	files := make(map[string]checkoutPath)
	for _, path := range paths {
		if path.kind == "File" {
			files[path.path] = path
		}
	}
	return files
}

func compareSyncFiles(direction string, before map[string]checkoutPath, after []checkoutPath, rules syncignore.Rules, promoted map[string]bool) []syncFileChange {
	if before == nil {
		return nil
	}
	var changes []syncFileChange
	// Retain only file paths; a directory replacing a file is still a file removal.
	present := make(map[string]bool, len(before))
	for _, path := range after {
		if path.kind != "File" {
			continue
		}
		present[path.path] = true
		if promoted[path.path] || ignoreSyncPath(rules, path.path) {
			continue
		}
		old, exists := before[path.path]
		if !exists {
			changes = append(changes, syncFileChange{direction, "added", path.path})
		} else if !old.unmaterialized && (old.id != path.id || old.mtime != path.mtime) {
			changes = append(changes, syncFileChange{direction, "updated", path.path})
		}
		if len(changes) == maxSyncFileChanges {
			return changes
		}
	}
	var removed []string
	for path, old := range before {
		if !old.unmaterialized && !present[path] && !ignoreSyncPath(rules, path) {
			removed = append(removed, path)
		}
	}
	slices.Sort(removed)
	for _, path := range removed[:min(len(removed), maxSyncFileChanges-len(changes))] {
		changes = append(changes, syncFileChange{direction, "deleted", path})
	}
	return changes
}

func (r _syncPublicationRound) recordSyncUpload(pending _syncPublicationState, snapshot worktreeSnapshot) {
	if r.config.syncFileChanges == nil {
		return
	}
	if len(pending.candidate.Parents) != 1 || pending.ExpectedHead != r.binding.SyncBase {
		if parent, ok := r.budget.commits[pending.ExpectedHead]; ok {
			r.recordTreeSyncUpload(parent.Root, pending.CandidateRoot, snapshot.objects)
		}
		return
	}
	scan := r.options.scanConfig
	useTree := scan.syncFileIndex == nil
	for path, old := range scan.ignoreIndex {
		if old.unmaterialized && !ignoreSyncPath(scan.ignore, path) {
			useTree = true // A rejoining path's index describes its last local copy, not Head.
			break
		}
	}
	if useTree {
		// Legacy path loading and the ignore overlay have already cached the baseline.
		r.recordTreeSyncUpload(r.binding.SyncBaseRoot, snapshot.root, snapshot.objects)
		return
	}
	r.config.syncFileChanges(compareSyncFiles("upload", scan.syncFileIndex, snapshot.paths, scan.ignore, nil))
}

// Publication is a cloud-side change relative to the real first parent, not
// relative to the binding's older Sync Base. Use only already available objects.
func (r _syncPublicationRound) recordTreeSyncUpload(before, after string, objects []scannedObject) {
	if r.config.syncFileChanges == nil || before == after {
		return
	}
	cache, err := openVerifiedCacheRoot(r.options.clientDir)
	if err != nil {
		return
	}
	defer cache.Close()
	directories := make(map[string][]byte)
	for _, value := range objects {
		if value.kind == "directories" {
			directories[value.id] = value.data
		}
	}
	load := func(id string) ([]object.DirectoryEntry, bool) {
		if id == "" {
			return nil, true
		}
		data, ok := directories[id]
		if !ok {
			var err error
			data, err = readLocalCheckoutObject(cache, "directories", id)
			if err != nil {
				return nil, false
			}
		}
		dir, err := object.VerifyDirectory(data, id)
		return dir.Entries, err == nil
	}
	var changes []syncFileChange
	filter := newSyncPathFilter(r.options.scanConfig.ignore)
	work := 0
	var walk func(string, string, string, int)
	walk = func(left, right, parent string, depth int) {
		if left == right || depth > _mergeMaxDepth || work >= _mergeMaxObjects || len(changes) == maxSyncFileChanges {
			return
		}
		before, knownBefore := load(left)
		after, knownAfter := load(right)
		if !knownBefore || !knownAfter {
			return // A missing cache entry cannot establish a change on this branch.
		}
		for (len(before) != 0 || len(after) != 0) && len(changes) < maxSyncFileChanges && work < _mergeMaxObjects {
			work++
			var old, next object.DirectoryEntry
			switch {
			case len(after) == 0 || len(before) != 0 && before[0].Name < after[0].Name:
				old, before = before[0], before[1:]
			case len(before) == 0 || after[0].Name < before[0].Name:
				next, after = after[0], after[1:]
			default:
				old, next, before, after = before[0], after[0], before[1:], after[1:]
			}
			name := old.Name
			if name == "" {
				name = next.Name
			}
			path := joinScanPath(parent, name)
			if len(path) > _mergeMaxPath || filter.excludesEntry(path, name, "Directory") {
				continue
			}
			var change string
			switch {
			case old.Type != "File" && next.Type == "File":
				change = "added"
			case old.Type == "File" && next.Type != "File":
				change = "deleted"
			case old.Type == "File" && (old.ID != next.ID || old.ModifiedAt != next.ModifiedAt):
				change = "updated"
			}
			if change != "" && !filter.excludesEntry(path, name, "File") {
				changes = append(changes, syncFileChange{"upload", change, path})
			}
			var oldDir, nextDir string
			if old.Type == "Directory" {
				oldDir = old.ID
			}
			if next.Type == "Directory" {
				nextDir = next.ID
			}
			walk(oldDir, nextDir, path, depth+1)
		}
	}
	walk(before, after, "", 0)
	r.config.syncFileChanges(changes)
}
