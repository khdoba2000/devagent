package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gitlab.com/barbertop/devagent/internal/release"
)

const relCols = `id, thread_id, task_id, status, version, branch, pr_url, tag, runs, tagged_at, created_at, updated_at`

// CreateRelease inserts r and sets its ID and timestamps.
func (s *Store) CreateRelease(r *release.Release) error {
	now := time.Now()
	r.CreatedAt, r.UpdatedAt = now, now
	runs, err := json.Marshal(nonNil(r.Runs))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO releases (thread_id, task_id, status, version, branch, pr_url, tag, runs, tagged_at, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)`, r.ThreadID, r.TaskID, r.Status, r.Version, r.Branch, r.PRURL, r.Tag, string(runs),
		unixNano(r.TaggedAt), now.UnixNano(), now.UnixNano())
	if err != nil {
		return err
	}
	if r.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	got, err := s.GetRelease(r.ID)
	if err != nil {
		return err
	}
	*r = got
	return nil
}

// SaveRelease updates every field of an existing release.
func (s *Store) SaveRelease(r release.Release) error {
	runs, err := json.Marshal(nonNil(r.Runs))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE releases SET thread_id=?, task_id=?, status=?, version=?, branch=?, pr_url=?, tag=?, runs=?, tagged_at=?, updated_at=?
WHERE id=?`, r.ThreadID, r.TaskID, r.Status, r.Version, r.Branch, r.PRURL, r.Tag, string(runs),
		unixNano(r.TaggedAt), time.Now().UnixNano(), r.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetRelease returns the release with the given ID.
func (s *Store) GetRelease(id int64) (release.Release, error) {
	return scanRelease(s.db.QueryRow(`SELECT `+relCols+` FROM releases WHERE id=?`, id))
}

// ActiveRelease returns the release still in progress (drafting, PR open or building),
// or ErrNotFound. There is at most one; if several exist, the newest wins.
func (s *Store) ActiveRelease() (release.Release, error) {
	return scanRelease(s.db.QueryRow(`SELECT `+relCols+` FROM releases WHERE status IN (?,?,?) ORDER BY id DESC LIMIT 1`,
		release.Drafting, release.PROpen, release.Building))
}

func scanRelease(row scanner) (release.Release, error) {
	var (
		r                        release.Release
		runs                     string
		tagged, created, updated int64
	)
	err := row.Scan(&r.ID, &r.ThreadID, &r.TaskID, &r.Status, &r.Version, &r.Branch, &r.PRURL, &r.Tag, &runs, &tagged, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(runs), &r.Runs); err != nil {
		return r, fmt.Errorf("decode release %d: %w", r.ID, err)
	}
	if r.Runs == nil {
		r.Runs = map[string]release.Run{}
	}
	if tagged != 0 {
		r.TaggedAt = time.Unix(0, tagged)
	}
	r.CreatedAt, r.UpdatedAt = time.Unix(0, created), time.Unix(0, updated)
	return r, nil
}

func nonNil(m map[string]release.Run) map[string]release.Run {
	if m == nil {
		return map[string]release.Run{}
	}
	return m
}

func unixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
