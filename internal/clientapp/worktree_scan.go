package clientapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	fscompat "github.com/mingming-cn/filecloud/internal/fscompat"
	"github.com/mingming-cn/filecloud/internal/object"
	"github.com/mingming-cn/filecloud/internal/syncignore"
)

type scannedObject struct {
	kind, id string
	data     []byte
}

type blockSource struct {
	path         string
	offset, size int64
}

type worktreeSnapshot struct {
	root          string
	objects       []scannedObject
	blocks        map[string]blockSource
	paths         []checkoutPath
	omitted       []checkoutPath
	ignored       map[string]bool
	traversalDirs map[string]bool
	needsCheckout bool
}

func (s worktreeSnapshot) indexPaths() []checkoutPath {
	if len(s.omitted) == 0 {
		return s.paths
	}
	paths := make([]checkoutPath, 0, len(s.paths)+len(s.omitted))
	omitted := make(map[string]bool, len(s.omitted))
	for _, path := range s.omitted {
		omitted[path.path] = true
	}
	for _, path := range s.paths {
		if !omitted[path.path] {
			paths = append(paths, path)
		}
	}
	return append(paths, s.omitted...)
}

type scanEntry struct {
	name, kind, id, modified string
}

type scanFault struct {
	phase, path string
	attempt     int
}

type worktreeScanConfig struct {
	ignore                     syncignore.Rules
	ignoreIndex                map[string]checkoutPath
	ignoredRootNames           map[string]bool
	ignoredPaths               map[string]bool
	trackedPaths               map[string]bool
	syncFileIndex              map[string]checkoutPath // Optional comparison baseline, not used by the scanner.
	verifiedFiles              scanFileCache
	recheckFile                string // Force an independent byte comparison even on a stamp hit.
	warning                    io.Writer
	fault                      func(scanFault) error
	ignoreUntrackedUnsupported bool
}

type unstableWorktreeError struct {
	path, detail string
}

func (e *unstableWorktreeError) Error() string {
	if e.path == "" {
		return "unstable worktree: " + e.detail
	}
	return fmt.Sprintf("unstable worktree at %q: %s", e.path, e.detail)
}

type fileState struct {
	device, inode uint64
	mode, nlink   uint64
	size          int64
	mtime, ctime  fscompat.Timespec
}

type listedEntry struct {
	name, kind string
	state      fileState
	hash       string
}

type scannedDirectory struct {
	state   fileState
	entries []listedEntry
}

type scanSession struct {
	ctx          context.Context
	blockBuffer  []byte
	config       worktreeScanConfig
	filter       syncPathFilter
	snapshot     worktreeSnapshot
	directories  map[string]scannedDirectory
	warned       map[string]bool
	filteredDirs map[string]bool
}

const scanRetryBudget = 3

func scanWorktree(root *openedWorktree) (worktreeSnapshot, error) {
	return scanWorktreeWithConfig(root, worktreeScanConfig{})
}

func scanWorktreeIgnoring(root *openedWorktree, ignoredRootNames map[string]bool) (worktreeSnapshot, error) {
	return scanWorktreeWithConfig(root, worktreeScanConfig{ignoredRootNames: ignoredRootNames})
}

func scanWorktreeWithConfig(root *openedWorktree, config worktreeScanConfig) (worktreeSnapshot, error) {
	return scanWorktreeContext(context.Background(), root, config)
}

func scanWorktreeContext(ctx context.Context, root *openedWorktree, config worktreeScanConfig) (worktreeSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return worktreeSnapshot{}, err
	}
	if err := root.validateIdentity(); err != nil {
		return worktreeSnapshot{}, err
	}
	directory, err := duplicateDirectory(root.directory, root.path)
	if err != nil {
		return worktreeSnapshot{}, fmt.Errorf("duplicate worktree root: %w", err)
	}
	defer directory.Close()
	session := scanSession{
		ctx:    ctx,
		config: config,
		filter: newSyncPathFilter(config.ignore),
		snapshot: worktreeSnapshot{
			blocks:  make(map[string]blockSource),
			paths:   make([]checkoutPath, 0, len(config.trackedPaths)),
			objects: make([]scannedObject, 0, len(config.trackedPaths)+1),
		},
		directories: make(map[string]scannedDirectory), warned: make(map[string]bool), filteredDirs: make(map[string]bool),
	}
	rootID, err := session.scanDirectory(directory, "")
	if err != nil {
		return worktreeSnapshot{}, err
	}
	if config.fault != nil {
		if err := config.fault(scanFault{phase: "before-final-validation"}); err != nil {
			return worktreeSnapshot{}, err
		}
	}
	if err := session.validateTree(root); err != nil {
		return worktreeSnapshot{}, err
	}
	if err := root.validateIdentity(); err != nil {
		return worktreeSnapshot{}, err
	}
	session.snapshot.root = rootID
	return session.snapshot, nil
}

func duplicateDirectory(directory *os.File, name string) (*os.File, error) {
	return fscompat.OpenDirectoryEnumeration(int(directory.Fd()), name)
}

func readDirectoryNames(directory *os.File, count int) ([]string, error) {
	enumeration, err := fscompat.OpenDirectoryEnumeration(int(directory.Fd()), directory.Name())
	if err != nil {
		return nil, err
	}
	names, readErr := enumeration.Readdirnames(count)
	return names, errors.Join(readErr, enumeration.Close())
}

func (session *scanSession) scanDirectory(directory *os.File, relative string) (string, error) {
	if err := validateWorktreeDirectoryHandle(int(directory.Fd())); err != nil {
		return "", fmt.Errorf("inspect worktree directory %q: %w", relative, err)
	}
	before, err := stateOf(directory)
	if err != nil {
		return "", fmt.Errorf("inspect directory %q: %w", relative, err)
	}
	if relative == "" && !mtimeRepresentable(time.Unix(before.mtime.Sec, before.mtime.Nsec)) {
		return "", fmt.Errorf("directory mtime outside checkout range at %q", relative)
	}
	first, err := session.enumerateDirectory(directory, relative)
	if err != nil {
		return "", err
	}
	if err := session.runFault("after-directory-enumeration-1", relative, 1); err != nil {
		return "", err
	}
	second, err := session.enumerateDirectory(directory, relative)
	if err != nil {
		return "", err
	}
	if err := session.runFault("after-directory-enumeration-2", relative, 1); err != nil {
		return "", err
	}
	if !sameListing(first, second) {
		return "", &unstableWorktreeError{relative, "directory entries changed between enumerations"}
	}
	// The final traversal checks the same sorted listing, so the entries can
	// carry their own verified states without a second map of every path.
	session.directories[relative] = scannedDirectory{state: before, entries: second}
	values := make([]scanEntry, 0, len(second))
	progress := progressFor(session.ctx)
	for i, entry := range second {
		childPath := joinScanPath(relative, entry.name)
		if progress != nil && (progress.Stage == "scan" || progress.Stage == "verify") {
			progress.current(childPath)
		}
		if err := session.runFault("before-open", childPath, 1); err != nil {
			return "", fmt.Errorf("open worktree path %q: %w", childPath, err)
		}
		child, stable, err := openListedAt(directory, entry, childPath)
		if err != nil {
			return "", err
		}
		var id string
		switch entry.kind {
		case "File":
			id, err = session.scanRegularFile(child, childPath, &stable)
		case "Directory":
			id, err = session.scanDirectory(child, childPath)
			stable = session.directories[childPath].state
		default:
			err = fmt.Errorf("unsupported worktree path type at %q", childPath)
		}
		closeErr := child.Close()
		if err != nil || closeErr != nil {
			return "", errors.Join(err, closeErr)
		}
		second[i].state, second[i].hash = stable, id
		if !mtimeRepresentable(time.Unix(stable.mtime.Sec, stable.mtime.Nsec)) {
			return "", fmt.Errorf("mtime outside checkout range at %q", childPath)
		}
		modified := formatScanTime(stable.mtime)
		values = append(values, scanEntry{entry.name, entry.kind, id, modified})
		size := int64(0)
		if entry.kind == "File" {
			size = stable.size
			if progress != nil && (progress.Stage == "scan" || progress.Stage == "verify") {
				progress.Completed++
			}
		}
		session.snapshot.paths = append(session.snapshot.paths, checkoutPath{path: childPath, kind: entry.kind, id: id,
			mtime: modified, size: size, device: stable.device, inode: stable.inode})
	}
	after, err := stateOf(directory)
	if err != nil || !session.sameDirectoryState(relative, before, after) {
		return "", &unstableWorktreeError{relative, "directory changed during scan"}
	}
	data, id, err := canonicalDirectory(relative, values)
	if err != nil {
		return "", err
	}
	session.snapshot.objects = append(session.snapshot.objects, scannedObject{"directories", id, data})
	return id, nil
}

func (session *scanSession) enumerateDirectory(directory *os.File, relative string) ([]listedEntry, error) {
	enumeration, err := fscompat.OpenDirectoryEnumeration(int(directory.Fd()), relative)
	if err != nil {
		return nil, fmt.Errorf("open directory enumeration %q: %w", relative, err)
	}
	entries, readErr := enumeration.Readdirnames(-1)
	closeErr := enumeration.Close()
	if readErr != nil || closeErr != nil {
		return nil, fmt.Errorf("read directory %q: %w", relative, errors.Join(readErr, closeErr))
	}
	result := make([]listedEntry, 0, len(entries))
	for _, name := range entries {
		if err := session.ctx.Err(); err != nil {
			return nil, err
		}
		if relative == "" && session.config.ignoredRootNames[name] {
			continue
		}
		path := joinScanPath(relative, name)
		if session.config.ignoredPaths[path] {
			continue
		}
		if session.filter.excludesEntry(path, name, "") && !syncJournalName(name) {
			session.filteredDirs[relative] = true
			session.markIgnored(path)
			continue
		}
		if !utf8.ValidString(name) || len(path) > 1024 {
			return nil, fmt.Errorf("invalid worktree path %q", path)
		}
		state, kind, err := inspectAt(directory, name, path)
		if err != nil {
			return nil, err
		}
		if session.filter.traversalOnly(path) && !syncJournalName(name) {
			if kind != "Directory" {
				session.markIgnored(path)
				continue
			}
			if session.snapshot.traversalDirs == nil {
				session.snapshot.traversalDirs = make(map[string]bool)
			}
			session.snapshot.traversalDirs[path] = true
		}
		if kind == "" {
			if session.config.ignoreUntrackedUnsupported && !session.config.trackedPaths[path] {
				session.warnUnsupported(path)
				continue
			}
			return nil, fmt.Errorf("unsupported worktree path type at %q", path)
		}
		result = append(result, listedEntry{name: name, kind: kind, state: state})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].name != result[j].name {
			return result[i].name < result[j].name
		}
		if result[i].kind != result[j].kind {
			return result[i].kind < result[j].kind
		}
		if result[i].state.device != result[j].state.device {
			return result[i].state.device < result[j].state.device
		}
		return result[i].state.inode < result[j].state.inode
	})
	return result, nil
}

func (session *scanSession) markIgnored(path string) {
	if session.snapshot.ignored == nil {
		session.snapshot.ignored = make(map[string]bool)
	}
	session.snapshot.ignored[path] = true
}

func inspectAt(directory *os.File, name, path string) (fileState, string, error) {
	var stat fscompat.Stat_t
	if err := fscompat.Fstatat(int(directory.Fd()), name, &stat, fscompat.AT_SYMLINK_NOFOLLOW); err != nil {
		return fileState{}, "", fmt.Errorf("inspect worktree path %q without following links: %w", path, err)
	}
	state := fileStateFromStat(stat)
	switch state.mode & fscompat.S_IFMT {
	case fscompat.S_IFREG:
		return state, "File", nil
	case fscompat.S_IFDIR:
		return state, "Directory", nil
	default:
		return state, "", nil
	}
}

func openListedAt(directory *os.File, listed listedEntry, path string) (*os.File, fileState, error) {
	fd, err := openScanChild(int(directory.Fd()), listed.name, listed.kind == "Directory")
	if err != nil {
		return nil, fileState{}, fmt.Errorf("open worktree path %q without following links: %w", path, err)
	}
	state, err := stateOfFD(fd)
	if err != nil || !sameIdentity(listed.state, state) || state.mode != listed.state.mode {
		fscompat.Close(fd)
		return nil, fileState{}, &unstableWorktreeError{path, "path changed while opening"}
	}
	return os.NewFile(uintptr(fd), path), state, nil
}

func (session *scanSession) scanRegularFile(file *os.File, path string, state *fileState) (string, error) {
	for attempt := 1; attempt <= scanRetryBudget; attempt++ {
		before := *state
		if before.size > object.MaxFileSize {
			return "", fmt.Errorf("file %q exceeds maximum size: %w", path, object.ErrPayloadTooLarge)
		}
		var stamp string
		if session.config.verifiedFiles != nil {
			stamp = scanStamp(before)
			if cached, ok := session.config.verifiedFiles.lookup(path, stamp, before.size); ok {
				if !verifyCachedBytes && session.config.recheckFile != path {
					return session.recordFile(path, before, cached.id, cached.data, cached.blocks, attempt)
				}
				if err := prepareScanVerification(file); err != nil {
					return "", err
				}
				actual, err := session.readFileBlocks(file, before.size)
				if err != nil {
					return "", err
				}
				if equalStrings(cached.blocks, actual) {
					after, err := stateOf(file)
					if err != nil {
						return "", err
					}
					if !sameState(before, after) {
						*state = after
						continue
					}
					return session.recordFile(path, before, cached.id, cached.data, cached.blocks, attempt)
				}
			}
			if stamp != "" {
				if err := prepareScanVerification(file); err != nil {
					return "", fmt.Errorf("prepare file verification %q: %w", path, err)
				}
			}
		}
		first, err := session.readFileBlocks(file, before.size)
		if err != nil {
			return "", fmt.Errorf("read worktree file %q: %w", path, err)
		}
		if err := session.runFault("after-file-read-1", path, attempt); err != nil {
			return "", err
		}
		middle, err := stateOf(file)
		if err != nil {
			return "", fmt.Errorf("inspect worktree file %q: %w", path, err)
		}
		second, err := session.readFileBlocks(file, middle.size)
		if err != nil {
			return "", fmt.Errorf("reread worktree file %q: %w", path, err)
		}
		if err := session.runFault("after-file-read-2", path, attempt); err != nil {
			return "", err
		}
		after, err := stateOf(file)
		if err != nil {
			return "", fmt.Errorf("inspect worktree file %q: %w", path, err)
		}
		*state = after
		if sameState(before, middle) && sameState(middle, after) && equalStrings(first, second) {
			data, id, err := canonicalFile(path, after.size, second)
			if err != nil {
				return "", err
			}
			if stamp != "" {
				session.config.verifiedFiles[path] = verifiedScanFile{stamp: stamp, id: id, data: data, blocks: second, dirty: true}
			}
			return session.recordFile(path, after, id, data, second, attempt)
		}
	}
	return "", &unstableWorktreeError{path, fmt.Sprintf("file changed across %d scan attempts", scanRetryBudget)}
}

func (session *scanSession) recordFile(path string, state fileState, id string, data []byte, blocks []string, attempt int) (string, error) {
	for index, blockID := range blocks {
		if _, exists := session.snapshot.blocks[blockID]; !exists {
			offset := int64(index) * object.MaxBlockSize
			session.snapshot.blocks[blockID] = blockSource{path: path, offset: offset, size: min(object.MaxBlockSize, state.size-offset)}
		}
	}
	session.snapshot.objects = append(session.snapshot.objects, scannedObject{"files", id, data})
	if err := session.runFault("after-file-scan", path, attempt); err != nil {
		return "", err
	}
	return id, nil
}

func (session *scanSession) readFileBlocks(file *os.File, size int64) ([]string, error) {
	if size >= parallelHashSize {
		return largeFileBlocks(session.ctx, file, size)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	blocks := make([]string, 0)
	if session.blockBuffer == nil {
		session.blockBuffer = make([]byte, object.MaxBlockSize)
	}
	buffer := session.blockBuffer
	for offset := int64(0); ; offset += object.MaxBlockSize {
		if err := session.ctx.Err(); err != nil {
			return nil, err
		}
		count, err := io.ReadFull(file, buffer)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		if offset+int64(count) > object.MaxFileSize {
			return nil, object.ErrPayloadTooLarge
		}
		blocks = append(blocks, object.ID(buffer[:count]))
		if errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
	}
	return blocks, nil
}

func (session *scanSession) validateTree(root *openedWorktree) error {
	directory, err := duplicateDirectory(root.directory, root.path)
	if err != nil {
		return fmt.Errorf("duplicate worktree root for validation: %w", err)
	}
	defer directory.Close()
	return session.validateDirectory(directory, "")
}

func (session *scanSession) validateDirectory(directory *os.File, relative string) error {
	expected, ok := session.directories[relative]
	if !ok {
		return &unstableWorktreeError{relative, "directory was not recorded"}
	}
	state, err := stateOf(directory)
	if err != nil {
		return fmt.Errorf("validate directory %q: %w", relative, err)
	}
	actual, err := session.enumerateDirectory(directory, relative)
	if err != nil {
		return err
	}
	if !session.sameDirectoryState(relative, expected.state, state) {
		return &unstableWorktreeError{relative, "directory metadata changed before final validation"}
	}
	if !sameListing(expected.entries, actual) {
		return &unstableWorktreeError{relative, "directory entries changed before final validation"}
	}
	for i, entry := range actual {
		if err := session.ctx.Err(); err != nil {
			return err
		}
		path := joinScanPath(relative, entry.name)
		if err := session.runFault("before-open", path, 1); err != nil {
			return fmt.Errorf("open worktree path %q during final validation: %w", path, err)
		}
		child, state, err := openListedAt(directory, entry, path)
		if err != nil {
			return err
		}
		recorded := expected.entries[i]
		if entry.kind != "Directory" && !sameState(recorded.state, state) {
			child.Close()
			return &unstableWorktreeError{path, "path changed before final validation"}
		}
		if entry.kind == "Directory" {
			err = session.validateDirectory(child, path)
		} else if state.ctime == (fscompat.Timespec{}) {
			blocks, readErr := session.readFileBlocks(child, state.size)
			if readErr != nil {
				err = readErr
			} else {
				_, id, objectErr := canonicalFile(path, state.size, blocks)
				err = objectErr
				if err == nil && id != recorded.hash {
					err = &unstableWorktreeError{path, "file content changed before final validation"}
				}
			}
		}
		if closeErr := child.Close(); err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
	}
	return nil
}

func (session *scanSession) runFault(phase, path string, attempt int) error {
	if session.config.fault == nil {
		return nil
	}
	return session.config.fault(scanFault{phase: phase, path: path, attempt: attempt})
}

func (session *scanSession) warnUnsupported(path string) {
	if session.warned[path] || session.config.warning == nil {
		return
	}
	session.warned[path] = true
	fmt.Fprintf(session.config.warning, "warning: ignoring untracked unsupported worktree path %q\n", path)
}

func stateOf(file *os.File) (fileState, error) {
	return stateOfFD(int(file.Fd()))
}

func statOfOpenFile(file *os.File) (fscompat.Stat_t, error) {
	var stat fscompat.Stat_t
	return stat, fscompat.Fstat(int(file.Fd()), &stat)
}

func stateOfFD(fd int) (fileState, error) {
	var stat fscompat.Stat_t
	if err := fscompat.Fstat(fd, &stat); err != nil {
		return fileState{}, err
	}
	return fileStateFromStat(stat), nil
}

func fileStateFromStat(stat fscompat.Stat_t) fileState {
	return fileState{device: uint64(stat.Dev), inode: stat.Ino, mode: uint64(stat.Mode), nlink: uint64(stat.Nlink),
		size: stat.Size, mtime: stat.Mtim, ctime: stat.Ctim}
}

func sameIdentity(left, right fileState) bool {
	return left.device == right.device && left.inode == right.inode
}

func sameState(left, right fileState) bool {
	return sameIdentity(left, right) && left.mode == right.mode && left.nlink == right.nlink && left.size == right.size &&
		left.mtime == right.mtime && left.ctime == right.ctime
}

// Changes to ignored children can change directory times, size and link count.
// The participating listing and every child's identity are still checked separately.
func (session *scanSession) sameDirectoryState(path string, before, after fileState) bool {
	if session.filteredDirs[path] {
		return sameIdentity(before, after) && before.mode == after.mode
	}
	return sameState(before, after)
}

func sameListing(left, right []listedEntry) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].name != right[index].name || left[index].kind != right[index].kind ||
			!sameIdentity(left[index].state, right[index].state) {
			return false
		}
	}
	return true
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func joinScanPath(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

func formatScanTime(value fscompat.Timespec) string {
	return canonicalProtocolMtime(time.Unix(value.Sec, value.Nsec))
}

func canonicalFile(path string, size int64, blocks []string) ([]byte, string, error) {
	data, err := (object.File{Size: size, Blocks: blocks}).CanonicalBytes()
	if err != nil {
		return nil, "", fmt.Errorf("construct file object for %q: %w", path, err)
	}
	return data, object.ID(data), nil
}

func canonicalDirectory(relative string, values []scanEntry) ([]byte, string, error) {
	dir := object.Directory{Entries: make([]object.DirectoryEntry, len(values))}
	for i, entry := range values {
		dir.Entries[i] = object.DirectoryEntry{Name: entry.name, Type: entry.kind, ID: entry.id, ModifiedAt: entry.modified}
	}
	data, err := dir.CanonicalBytes()
	if err != nil {
		return nil, "", fmt.Errorf("invalid worktree directory %q: %w", relative, err)
	}
	return data, object.ID(data), nil
}

// These wrappers keep checkout recovery on the same stable scanner primitives.
func openScannableAt(directory *os.File, name, path string) (*os.File, os.FileInfo, error) {
	state, kind, err := inspectAt(directory, name, path)
	if err != nil {
		return nil, nil, err
	}
	if kind == "" {
		return nil, nil, fmt.Errorf("unsupported worktree path type at %q", path)
	}
	file, _, err := openListedAt(directory, listedEntry{name: name, kind: kind, state: state}, path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

func scanRegularFile(file *os.File, path string, _ os.FileInfo, snapshot *worktreeSnapshot) (string, error) {
	state, err := stateOf(file)
	if err != nil {
		return "", err
	}
	session := scanSession{ctx: context.Background(), snapshot: *snapshot}
	id, err := session.scanRegularFile(file, path, &state)
	*snapshot = session.snapshot
	return id, err
}

func scanDirectory(directory *os.File, relative string, snapshot *worktreeSnapshot) (string, error) {
	session := scanSession{ctx: context.Background(), snapshot: *snapshot,
		directories: make(map[string]scannedDirectory), warned: make(map[string]bool)}
	id, err := session.scanDirectory(directory, relative)
	*snapshot = session.snapshot
	return id, err
}

func (root *openedWorktree) readBlock(source blockSource, expectedID string) ([]byte, error) {
	file, err := root.openRelative(source.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, source.size)
	_, err = file.ReadAt(data, source.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("reread block from %q: %w", source.path, err)
	}
	if err != nil || object.ID(data) != expectedID {
		return nil, &unstableWorktreeError{source.path, "worktree changed during upload"}
	}
	return data, nil
}

func (root *openedWorktree) openRelative(relative string) (*os.File, error) {
	current, err := fscompat.Dup(int(root.directory.Fd()))
	if err != nil {
		return nil, err
	}
	components := strings.Split(relative, "/")
	for index, component := range components {
		next, openErr := openScanChild(current, component, index < len(components)-1)
		fscompat.Close(current)
		if openErr != nil {
			return nil, fmt.Errorf("reopen worktree path %q: %w", relative, openErr)
		}
		current = next
	}
	return os.NewFile(uintptr(current), relative), nil
}
