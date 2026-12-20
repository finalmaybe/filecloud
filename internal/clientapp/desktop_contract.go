package clientapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mingming-cn/filecloud/internal/cliconfig"
	"github.com/mingming-cn/filecloud/internal/fscompat"
)

// Machine mode returns either the complete normal response or a redacted error envelope.
// Streaming sync has a separate JSONL contract; never buffer watch output.
func runMachine(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, build BuildInfo) error {
	originalArgs := args
	prefix, args, err := cliconfig.SplitLeading(args)
	if err != nil {
		return writeMachineFailure(stdout, err)
	}
	valid := len(args) > 0 && slices.Contains([]string{"version", "check-server", "login", "login-start", "login-totp", "logout"}, args[0])
	if len(args) >= 2 && args[0] == "library" {
		valid = slices.Contains([]string{"list", "create", "bindings", "bind", "unbind", "status", "undo-deletion", "restore", "check-directory", "inspect"}, args[1]) || (len(args) >= 3 && args[1] == "history" && args[2] == "list")
	}
	if !valid {
		return errors.New("unsupported machine command")
	}
	var result bytes.Buffer
	switch args[0] {
	case "login-start":
		err = runLogin(ctx, slices.Concat(prefix, args[1:]), stdin, &result, io.Discard, true)
	case "login-totp":
		err = completeDesktopLogin(ctx, slices.Concat(prefix, args[1:]), stdin, &result)
	default:
		err = Run(ctx, originalArgs, stdin, &result, io.Discard, build)
	}
	if err != nil {
		return writeMachineFailure(stdout, err)
	}
	if len(args) >= 2 && args[0] == "library" && args[1] == "restore" {
		return json.NewEncoder(stdout).Encode(struct{}{})
	} // The durable impact is available through library status.
	_, err = result.WriteTo(stdout)
	return err
}

func writeMachineFailure(stdout io.Writer, err error) error {
	code := syncErrorCode(err)
	return errors.Join(errors.New(code), json.NewEncoder(stdout).Encode(syncMessage{Type: "result", Outcome: "failed", Code: code}))
}

// Probe without credentials before the user submits an account password.
func checkServer(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := cliconfig.NewFlagSet("check-server", stderr)
	raw := flags.String("server", "", "Filecloud server URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	base, err := validateServerURL(*raw)
	if err != nil || flags.NArg() != 0 {
		return errors.New("invalid server address")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probe, http.MethodGet, base.JoinPath("healthz").String(), nil)
	if err != nil {
		return err
	}
	res, err := noRedirectClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var reply struct {
		RetCode *int
		Message string
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reply) != nil || reply.RetCode == nil || *reply.RetCode != 0 || reply.Message != "success" {
		return errors.New("service not ready")
	}
	return json.NewEncoder(out).Encode(struct{}{})
}

func checkBindingDirectory(ctx context.Context, args []string, out, stderr io.Writer, checkFilesystem func(*os.File) error) error {
	flags := cliconfig.NewFlagSet("library check-directory", stderr)
	path := flags.String("worktree", "", "Local worktree directory")
	files := registerLibrarySyncFiles(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	rules, err := files.load()
	if err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("select a worktree directory")
	}
	root, err := openWorktreeRoot(*path, checkFilesystem)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.validateIdentity(); err != nil {
		return err
	}
	if err := fscompat.CheckDirectoryWriteAccess(root.directory); err != nil {
		return err
	}
	names, err := readDirectoryNames(root.directory, -1)
	if err != nil {
		return err
	}
	if rules.Active() {
		snapshot, err := scanSyncSnapshot(ctx, bindOptions{worktreeRoot: root, scanConfig: worktreeScanConfig{ignore: rules}}, "")
		if err != nil {
			return err
		}
		names = names[:0]
		for _, value := range snapshot.paths {
			if !strings.Contains(value.path, "/") {
				names = append(names, value.path)
			}
		}
	}
	return json.NewEncoder(out).Encode(struct {
		Empty      bool
		Filesystem string
		LocalItems int
	}{len(names) == 0, map[string]string{"linux": "ext4", "darwin": "APFS", "windows": "NTFS"}[runtime.GOOS], len(names)})
}

type localBinding struct {
	LibraryID string `json:"LibraryId"`
	DeviceID  string `json:"DeviceId"`
	Worktree  string
	Phase     string
}

func runLibraryBindings(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := cliconfig.NewFlagSet("library bindings", stderr)
	location := flags.String("client-dir", "", "Filecloud client state directory")
	server := flags.String("server", "", "Filecloud server URL")
	owner := flags.String("user-id", "", "Account ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *location == "" || !validClientUUID(*owner) || flags.NArg() != 0 {
		return errors.New("usage: filecloud-client library bindings --client-dir path --server url --user-id uuid")
	}
	base, err := validateServerURL(*server)
	if err != nil {
		return err
	}
	dir, err := canonicalStateDir(*location)
	if err != nil {
		return err
	}
	records := []localBinding{}
	path := filepath.Join(dir, _clientDatabaseName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return json.NewEncoder(out).Encode(records)
	} else if err != nil {
		return err
	}
	db, err := openClientDB(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	// A checkout can precede the first binding; after binding, the row in bindings wins.
	rows, err := db.QueryContext(ctx, `SELECT library_id,device_id,worktree,CASE MIN(priority) WHEN 0 THEN 'bound' ELSE 'binding' END FROM (
 SELECT library_id,device_id,worktree,0 AS priority FROM bindings WHERE server_url=?1 AND user_id=?2
 UNION ALL SELECT library_id,device_id,worktree,1 FROM bind_intents WHERE server_url=?1 AND user_id=?2
 UNION ALL SELECT library_id,device_id,worktree,1 FROM pending_checkouts WHERE server_url=?1 AND user_id=?2
 ) GROUP BY library_id,device_id,worktree ORDER BY library_id,worktree`, strings.TrimSuffix(strings.ToLower(base.String()), "/"), *owner)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v localBinding
		if err := rows.Scan(&v.LibraryID, &v.DeviceID, &v.Worktree, &v.Phase); err != nil {
			return err
		}
		records = append(records, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(records)
}

var (
	errInvalidSyncRules   = errors.New("cannot load sync rules")
	errLibraryUnavailable = errors.New("library is deleted or no longer available; local files retained")
	errSyncBusy           = errors.New("binding synchronization is already running")
	errNonemptyWorktree   = errors.New("local worktree is non-empty; local import requires --import-local (issue #8)")
	errSyncBeforeRestore  = errors.New("worktree is not converged with Sync Base and Head; run sync first")
	errDAVEditing         = errors.New("文档正在网络盘中编辑，本地修改已保留")
	errCannotImport       = errors.New("local and remote libraries are both non-empty; bind requires an empty worktree or empty remote library")
)

type syncStream struct {
	writer      io.Writer
	unchanged   bool
	fileChanges []syncFileChange
}
type syncMessage struct {
	Type    string `json:"type"`
	Outcome string `json:"outcome,omitempty"`
	Code    string `json:"code,omitempty"`
}

func (s *syncStream) observe(event string) error {
	if event == "no_change" {
		s.unchanged = true
		return nil
	}
	return json.NewEncoder(s.writer).Encode(syncMessage{Type: event})
}
func (s *syncStream) recordFileChanges(changes []syncFileChange) {
	s.fileChanges = append(s.fileChanges, changes...)
	if len(s.fileChanges) > maxSyncFileChanges {
		s.fileChanges = s.fileChanges[len(s.fileChanges)-maxSyncFileChanges:]
	}
}

func (s *syncStream) finish(err error) error {
	msg := syncMessage{Type: "result", Outcome: "ok"}
	if s.unchanged {
		msg.Outcome = "no_change"
	}
	if err != nil {
		msg.Outcome = "failed"
		msg.Code = syncErrorCode(err)
		if msg.Code == "delete_confirmation" {
			msg.Outcome = "needs_confirmation"
		}
		err = errors.New(msg.Code)
	}
	enc := json.NewEncoder(s.writer)
	// A newer Head is detected only after the pinned checkout has been finalized.
	if msg.Outcome == "ok" || msg.Code == "head_advanced" {
		for _, change := range s.fileChanges {
			if err := enc.Encode(struct {
				Type string `json:"type"`
				syncFileChange
			}{"file_changed", change}); err != nil {
				return err
			}
		}
	}
	return errors.Join(err, enc.Encode(msg))
}

type staleSyncCandidate string

func (e staleSyncCandidate) Error() string { return string(e) }

func syncErrorCode(err error) string {
	var stale staleSyncCandidate
	var del *deleteConfirmationRequiredError
	var response *remoteStatusError
	// syscall.Errno also implements net.Error, including local disk errors.
	var network *url.Error
	var transient *transientRemoteError
	switch {
	case errors.Is(err, errLibraryUnavailable):
		return "library_unavailable"
	case errors.Is(err, errLibraryPageExpired):
		return "library_page_expired"
	case errors.Is(err, errWorktreeOverlap):
		return "worktree_overlap"
	case errors.Is(err, errFSJournalRootChanged):
		return "worktree_replaced"
	case errors.Is(err, errBoundWorktreeMissing):
		return "worktree_missing"
	case errors.Is(err, errUndoInProgress):
		return "undo_in_progress"
	case errors.Is(err, errUndoListMissing):
		return "undo_list_missing"
	case errors.Is(err, errUndoSourceMissing):
		return "undo_source_missing"
	case errors.Is(err, errUndoOccupied):
		return "undo_occupied"
	case fscompat.IsSharingViolation(err):
		return "file_in_use"
	case errors.Is(err, syscall.ENOSPC):
		return "disk_full"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, errHeadAdvancedDuringCheckout):
		return "head_advanced"
	case errors.Is(err, errSyncBaseUnavailable):
		return "sync_base_unavailable"
	case errors.Is(err, errSyncBeforeRestore):
		return "sync_first"
	case errors.Is(err, errDAVEditing):
		return "dav_locked"
	case errors.Is(err, _errWrongRestorePrefix):
		return "stale_candidate"
	case errors.Is(err, errUnsupportedFilesystem):
		return "unsupported_fs"
	case errors.Is(err, errNonemptyWorktree):
		return "import_required"
	case errors.Is(err, errMergeNameCollision):
		return "merge_name_collision"
	case errors.Is(err, errCannotImport):
		return "no_common_base"
	case errors.As(err, &del):
		return "delete_confirmation"
	case errors.Is(err, errInvalidSyncRules):
		return "invalid_sync_rules"
	case errors.Is(err, errSyncIgnoreBlocked):
		return "ignore_blocked"
	case errors.Is(err, errCheckoutIgnoreRulesChanged):
		return "ignore_rules_changed"
	case errors.Is(err, errSyncBusy):
		return "busy"
	case errors.As(err, &stale), errors.Is(err, _errNoProtectedDeletion), errors.Is(err, _errWrongDeletePrefix):
		return "stale_candidate"
	case errors.Is(err, errLoginExpired):
		return "login_expired"
	case errors.Is(err, errLoginTOTPCode):
		return "totp_required"
	case errors.Is(err, errLoginTOTPLimited):
		return "totp_limited"
	case errors.As(err, &response) && response.status == http.StatusUnauthorized:
		return "auth_required"
	case errors.As(err, &network):
		return "offline"
	case errors.As(err, &transient):
		return "retry_later"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	default:
		return "unknown"
	}
}
