package storage

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

type RetentionPreview struct {
	Count, RestoredRecords int
	First, Last            string
	Bytes                  int64
	Token                  string
}

type SpaceUsage struct {
	Versions                  int
	ContentBytes, Reclaimable int64
}

// LibrarySpace counts each retained block once, including trash and history.
// It never returns a confirmation token for changing the retention policy.
func (s *Store) LibrarySpace(ctx context.Context, l Library, now time.Time) (SpaceUsage, error) {
	var usage SpaceUsage
	next := l.Retention
	next.HistoryDays = 1
	impact, err := s.compareRetention(ctx, l, next, now, &usage)
	usage.Reclaimable = impact.Bytes
	return usage, err
}

// PreviewRetention compares content blocks, not file sizes: shared blocks cannot be freed twice.
func (s *Store) PreviewRetention(ctx context.Context, l Library, next Retention, now time.Time) (RetentionPreview, error) {
	return s.compareRetention(ctx, l, next, now, nil)
}

func (s *Store) compareRetention(ctx context.Context, l Library, next Retention, now time.Time, usage *SpaceUsage) (RetentionPreview, error) {
	var out RetentionPreview
	defaults, err := s.Defaults(ctx)
	if err != nil {
		return out, err
	}
	days := next.HistoryDays
	if days == 0 {
		days = defaults.HistoryDays
	}
	previous := l.HistoryDays
	if previous == 0 {
		previous = defaults.HistoryDays
	}
	if usage == nil && (days < 0 || (previous >= 0 && days >= previous)) {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.commit_id,p.published_at,p.commit_id<>l.head_commit_id AND p.published_at+86400*CAST($2 AS BIGINT)<=$1 `+expiryFrom+` WHERE p.owner_user_id=$3 AND p.library_id=$4 AND NOT (`+expiredPredicate+`) ORDER BY p.published_at,p.commit_id`, now.Unix(), days, l.OwnerUserID, l.ID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	type snapshot struct {
		id      string
		expires bool
	}
	var snapshots []snapshot
	for rows.Next() {
		var r snapshot
		var at int64
		if err := rows.Scan(&r.id, &at, &r.expires); err != nil {
			return out, err
		}
		snapshots = append(snapshots, r)
		if usage != nil && l.HeadCommitID != nil && r.id != *l.HeadCommitID {
			usage.Versions++
		}
		if r.expires {
			day := time.Unix(at, 0).UTC().Format(time.DateOnly)
			if out.Count == 0 {
				out.First = day
			}
			out.Count++
			out.Last = day
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM trash_content WHERE owner=$1 AND library=$2 AND expires_at>$3 AND restored<>0 AND bin_deadline<=$3 AND restored+86400*CAST($4 AS BIGINT)<=$3`, l.OwnerUserID, l.ID, now.Unix(), days).Scan(&out.RestoredRecords)
	if err != nil {
		return out, err
	}
	if usage == nil && out.Count == 0 && out.RestoredRecords == 0 {
		out.Token = out.confirmation(l, next, defaults)
		return out, nil
	}
	g := GarbageCollector{objectsDir: s.objectsDir}
	live := map[gcObjectKey]struct{}{}
	old := map[gcObjectKey]struct{}{}
	for _, r := range snapshots {
		data, err := g.readPublishedObject(gcObjectKey{l.OwnerUserID, l.ID, "commits", r.id})
		if err != nil {
			return out, err
		}
		commit, err := object.VerifyCommit(data, r.id)
		if err != nil {
			return out, err
		}
		target := live
		if r.expires {
			target = old
		}
		if err := g.markSnapshot(ctx, target, l.OwnerUserID, l.ID, commit.Root, true); err != nil {
			return out, err
		}
	}
	pins, err := s.db.QueryContext(ctx, `SELECT DISTINCT kind,object_id,restored<>0 AND bin_deadline<=$1 AND restored+86400*CAST($2 AS BIGINT)<=$1 FROM trash_content WHERE owner=$3 AND library=$4 AND expires_at>$1`, now.Unix(), days, l.OwnerUserID, l.ID)
	if err != nil {
		return out, err
	}
	defer pins.Close()
	for pins.Next() {
		var kind, id string
		var expires bool
		if err := pins.Scan(&kind, &id, &expires); err != nil {
			return out, err
		}
		target := live
		if expires {
			target = old
		}
		if kind == "Directory" {
			err = g.markSnapshot(ctx, target, l.OwnerUserID, l.ID, id, true)
		} else {
			err = g.markFile(ctx, target, l.OwnerUserID, l.ID, id, true)
		}
		if err != nil {
			return out, err
		}
	}
	if err := pins.Err(); err != nil {
		return out, err
	}
	out.Bytes, err = s.blockBytes(ctx, old, live)
	if err != nil {
		return out, err
	}
	if usage != nil {
		kept, err := s.blockBytes(ctx, live, nil)
		if err != nil {
			return out, err
		}
		usage.ContentBytes = kept + out.Bytes
	} else {
		out.Token = out.confirmation(l, next, defaults)
	}
	return out, nil
}

func (s *Store) blockBytes(ctx context.Context, blocks, exclude map[gcObjectKey]struct{}) (int64, error) {
	var size int64
	for k := range blocks {
		if k.kind != "blocks" {
			continue
		}
		if _, kept := exclude[k]; kept {
			continue
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		info, err := os.Stat(s.objectPath(k.owner, k.library, k.kind, k.id))
		if err != nil {
			return 0, err
		}
		size += info.Size()
	}
	return size, nil
}

func (p RetentionPreview) confirmation(l Library, next, defaults Retention) string {
	return object.ID([]byte(fmt.Sprintf("%s:%s:%d:%v:%v:%v:%s:%s:%d:%d:%d", l.OwnerUserID, l.ID, l.HeadVersion, l.Retention, next, defaults, p.First, p.Last, p.Count, p.Bytes, p.RestoredRecords)))
}

// PreviewDefaultHistory summarizes only libraries which inherit the global setting.
func (s *Store) PreviewDefaultHistory(ctx context.Context, days int, now time.Time) (RetentionPreview, error) {
	var total RetentionPreview
	rows, err := s.db.QueryContext(ctx, `SELECT owner_user_id,id FROM libraries WHERE history_days=0 AND deleted_until=0 ORDER BY owner_user_id,id`)
	if err != nil {
		return total, err
	}
	defer rows.Close()
	for rows.Next() {
		var owner, id string
		if err := rows.Scan(&owner, &id); err != nil {
			return total, err
		}
		l, err := s.GetLibrary(ctx, owner, id)
		if err != nil {
			return total, err
		}
		next := l.Retention
		next.HistoryDays = days
		p, err := s.PreviewRetention(ctx, l, next, now)
		if err != nil {
			return total, err
		}
		total.Count += p.Count
		total.Bytes += p.Bytes
		total.RestoredRecords += p.RestoredRecords
		if p.First != "" && (total.First == "" || p.First < total.First) {
			total.First = p.First
		}
		if p.Last > total.Last {
			total.Last = p.Last
		}
		total.Token = object.ID([]byte(total.Token + p.Token))
	}
	return total, rows.Err()
}

func (s *Store) SetRetention(ctx context.Context, l Library, next Retention, now time.Time) error {
	done := s.UseLibrary(l.OwnerUserID, l.ID)
	defer done()
	tx, err := beginMetadataWrite(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if l.HistoryDays != next.HistoryDays {
		if err := sealExpired(ctx, tx, `l.owner_user_id=$2 AND l.id=$3`, now, l.OwnerUserID, l.ID); err != nil {
			return err
		}
	}
	r, err := tx.ExecContext(ctx, `UPDATE libraries SET history_days=$1,trash_days=$2 WHERE owner_user_id=$3 AND id=$4 AND head_version=$5 AND trash_days=$6 AND history_days=$7 AND deleted_until=0`, next.HistoryDays, next.TrashDays, l.OwnerUserID, l.ID, l.HeadVersion, l.TrashDays, l.HistoryDays)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrHeadConflict
	}
	return tx.Commit()
}
