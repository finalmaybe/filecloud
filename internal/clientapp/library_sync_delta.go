package clientapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// A deletion can have no install intents. Keep the plan kind until cleanup or
// rollback has finished, even when all of its individual rows have been consumed.
const checkoutDeltaSchema = `CREATE TABLE checkout_delta_plans (
 worktree TEXT PRIMARY KEY NOT NULL REFERENCES pending_checkouts(worktree) ON DELETE CASCADE)`

func validateCheckoutDeltaSchema(ctx context.Context, db clientSchemaQuerier) error {
	var schema string
	var triggers int
	err := db.QueryRowContext(ctx, `SELECT sql, (SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='checkout_delta_plans')
		FROM sqlite_schema WHERE type='table' AND name='checkout_delta_plans'`).Scan(&schema, &triggers)
	if err != nil || triggers != 0 || canonicalSQLiteSQL(schema) != canonicalSQLiteSQL(checkoutDeltaSchema) {
		return errors.Join(errors.New("invalid incremental checkout schema"), err)
	}
	return nil
}

func hasCheckoutDelta(ctx context.Context, db *sql.DB, worktree string) (bool, error) {
	var found bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM checkout_delta_plans WHERE worktree=?)`, worktree).Scan(&found)
	return found, err
}

func incrementalFileOwner(ctx context.Context, db *sql.DB, action fsAction) (string, error) {
	file, err := loadCheckoutFileReplacement(ctx, db, action.Worktree)
	if err != nil {
		return "", err
	}
	path := joinScanPath(action.Parent, action.Source)
	if file != "" {
		if file != path {
			return "", errors.New("journal action is outside the replacement scope")
		}
		return file, nil
	}
	delta, err := hasCheckoutDelta(ctx, db, action.Worktree)
	if err != nil || !delta {
		return "", err
	}
	return path, nil
}

type incrementalCheckoutPlan struct {
	captures    map[string]checkoutPath // Old files and outermost removed subtrees.
	targets     []checkoutPath          // In target tree order: a parent precedes its children.
	parents     map[string]bool         // Existing directories whose identities must be retained.
	dirs        map[string]retainedCheckoutDirectory
	replacement string // Keep the stage-before-capture path for a single file.
}

func (options bindOptions) updatesDirectory(path string) bool {
	return options.delta != nil && options.delta.parents[path] || isCheckoutAncestor(path, options.syncFileReplacement)
}

func incrementalCheckoutTargets(baseline, targets []checkoutPath) *incrementalCheckoutPlan {
	base := make(map[string]*checkoutPath, len(baseline))
	for i := range baseline {
		base[baseline[i].path] = &baseline[i]
	}
	current := make(map[string]*checkoutPath, len(targets))
	changed := make(map[string]bool)
	for i := range targets {
		target := &targets[i]
		current[target.path] = target
		prior := base[target.path]
		// A directory ID includes its children. An ID change alone does not
		// require moving the directory or any of its unchanged children.
		if prior == nil || prior.kind != target.kind || prior.mtime != target.mtime ||
			target.kind == "File" && (prior.id != target.id || prior.size != target.size) {
			changed[target.path] = true
		}
	}
	plan := &incrementalCheckoutPlan{captures: make(map[string]checkoutPath), parents: make(map[string]bool)}
	for _, prior := range baseline {
		target := current[prior.path]
		if target != nil && prior.kind == target.kind && (prior.kind == "Directory" || !changed[prior.path]) {
			continue
		}
		parent, _ := splitFSActionPath(prior.path)
		if parent != "" && (current[parent] == nil || current[parent].kind != "Directory") {
			continue // The ancestor recovery owns the entire old subtree.
		}
		plan.captures[prior.path] = prior
		changed[prior.path] = true
	}
	ancestors := syncPathAncestors(changed)
	for _, target := range targets {
		if !changed[target.path] && !ancestors[target.path] {
			continue
		}
		if prior := base[target.path]; target.kind == "Directory" && prior != nil && prior.kind == "Directory" {
			plan.parents[target.path] = true
		}
		plan.targets = append(plan.targets, target)
	}
	if len(plan.captures) == 1 {
		for path, old := range plan.captures {
			if target := current[path]; target != nil && target.kind == "File" && old.kind == "File" && len(plan.targets) == strings.Count(path, "/")+1 {
				plan.replacement = path
			}
		}
	}
	if plan.replacement == "" && len(plan.parents) == 0 && len(plan.targets) == len(targets) {
		return nil // No unchanged paths to keep.
	}
	return plan
}

type checkoutIdentities map[string][2]uint64

// Read once before finalization: the final filesystem check runs inside the
// Sync Base transaction and must not open a second database transaction.
func installedCheckoutIdentities(ctx context.Context, db *sql.DB, worktree string, targets []checkoutPath) (checkoutIdentities, error) {
	rows, err := db.QueryContext(ctx, `SELECT path, CASE type WHEN 'File' THEN temp_device ELSE target_device END,
		CASE type WHEN 'File' THEN temp_inode ELSE target_inode END FROM checkout_paths WHERE worktree=? AND completed=1`, worktree)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(checkoutIdentities, len(targets))
	for rows.Next() {
		var path string
		var device, inode uint64
		if err := rows.Scan(&path, &device, &inode); err != nil {
			return nil, err
		}
		ids[path] = [2]uint64{device, inode}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, target := range targets {
		if id := ids[target.path]; id[0] == 0 || id[1] == 0 {
			return nil, fmt.Errorf("checkout path %q has no installed identity", target.path)
		}
	}
	return ids, nil
}

func (ids checkoutIdentities) verify(snapshot worktreeSnapshot) error {
	found := 0
	for _, path := range snapshot.paths {
		if id, ok := ids[path.path]; ok {
			if id != [2]uint64{path.device, path.inode} {
				return fmt.Errorf("installed checkout path %q changed identity", path.path)
			}
			found++
		}
	}
	if found != len(ids) {
		return errors.New("installed checkout path is missing")
	}
	return nil
}

// Rebuild the scope from the pinned snapshots, never from a half-installed
// worktree. v30 also persisted a strict subset for additions without a marker.
func resumeIncrementalCheckout(ctx context.Context, db *sql.DB, options bindOptions, baseRoot string, targets []checkoutPath, promotions int) (*incrementalCheckoutPlan, error) {
	delta, err := hasCheckoutDelta(ctx, db, options.worktree)
	if err != nil {
		return nil, err
	}
	if !delta {
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM checkout_paths WHERE worktree=?`, options.worktree).Scan(&count); err != nil || count == len(targets) {
			return nil, err
		}
		if count == 0 {
			return nil, errors.New("missing checkout intents")
		}
	}
	baseline, _, err := deriveRemotePathsWithRules(ctx, options, baseRoot, options.scanConfig.ignore, scannedCheckoutFiles(targets))
	if err != nil {
		return nil, err
	}
	plan := incrementalCheckoutTargets(baseline, targets)
	if plan == nil || plan.replacement != "" || promotions != 0 || !delta && len(plan.captures) != 0 {
		return nil, errors.New("incremental checkout does not match the pinned snapshots")
	}
	captures, err := loadSyncRecoveries(ctx, db, options.worktree)
	if err != nil || len(captures) != len(plan.captures) {
		return nil, errors.Join(errors.New("incremental checkout capture count changed"), err)
	}
	for _, recovery := range captures {
		prior, ok := plan.captures[recovery.path]
		if !ok || prior.kind != recovery.kind || prior.id != recovery.id || prior.mtime != recovery.mtime || prior.size != recovery.size {
			return nil, fmt.Errorf("incremental checkout capture %q does not match Sync Base", recovery.path)
		}
	}
	options.delta = plan
	return plan, validateIncrementalIntents(ctx, db, options, plan.targets)
}
