// Package store persists tasks in SQLite.
package store

import (
	"database/sql"
	_ "embed" // schema
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // driver

	"gitlab.com/barbertop/devagent/internal/task"
)

//go:embed schema.sql
var schema string

// ErrNotFound means no task matched.
var ErrNotFound = errors.New("task not found")

// Store is a SQLite-backed task store.
type Store struct{ db *sql.DB }

// Open opens (and if needed creates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const cols = `id, thread_id, title, description, phase, failed_from, session_id, affected_repos, branch,
pr_urls, fix_attempts, addendum_n, pending_repos, run_in_flight, run_pid, last_run, pending, created_at, updated_at`

// Create inserts t and sets its ID and timestamps.
func (s *Store) Create(t *task.Task) error {
	now := time.Now()
	t.CreatedAt, t.UpdatedAt = now, now
	a, err := encode(t)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO tasks (thread_id, title, description, phase, failed_from, session_id,
affected_repos, branch, pr_urls, fix_attempts, addendum_n, pending_repos, run_in_flight, run_pid, last_run, pending, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, a[1:]...)
	if err != nil {
		return err
	}
	t.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	// Re-read so the caller holds exactly what is stored (time precision).
	got, err := s.Get(t.ID)
	if err != nil {
		return err
	}
	*t = got
	return nil
}

// Save updates every field of an existing task.
func (s *Store) Save(t task.Task) error {
	t.UpdatedAt = time.Now()
	a, err := encode(&t)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE tasks SET thread_id=?, title=?, description=?, phase=?, failed_from=?, session_id=?,
affected_repos=?, branch=?, pr_urls=?, fix_attempts=?, addendum_n=?, pending_repos=?, run_in_flight=?, run_pid=?, last_run=?, pending=?, created_at=?, updated_at=?
WHERE id=?`, append(a[1:], t.ID)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Get returns the task with the given ID.
func (s *Store) Get(id int64) (task.Task, error) {
	return s.one(`SELECT `+cols+` FROM tasks WHERE id=?`, id)
}

// ByThread returns the task owning a Telegram topic.
func (s *Store) ByThread(threadID int) (task.Task, error) {
	return s.one(`SELECT `+cols+` FROM tasks WHERE thread_id=? ORDER BY id DESC LIMIT 1`, threadID)
}

// Active returns tasks that are not done or cancelled, oldest first.
func (s *Store) Active() ([]task.Task, error) {
	rows, err := s.db.Query(`SELECT `+cols+` FROM tasks WHERE phase NOT IN (?, ?) ORDER BY id`, task.Done, task.Cancelled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []task.Task
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LogMessage records a message exchanged on a task.
func (s *Store) LogMessage(taskID int64, role, text string) error {
	_, err := s.db.Exec(`INSERT INTO messages (task_id, role, text, created_at) VALUES (?,?,?,?)`,
		taskID, role, text, time.Now().UnixNano())
	return err
}

func (s *Store) one(q string, arg any) (task.Task, error) {
	t, err := scan(s.db.QueryRow(q, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

type scanner interface{ Scan(...any) error }

func scan(r scanner) (task.Task, error) {
	var (
		t                    task.Task
		phase, failed        string
		repos, urls, pending string
		pendingRepos         string
		lastRun              string
		inFlight             int
		created, updated     int64
	)
	err := r.Scan(&t.ID, &t.ThreadID, &t.Title, &t.Description, &phase, &failed, &t.SessionID, &repos,
		&t.Branch, &urls, &t.FixAttempts, &t.AddendumN, &pendingRepos, &inFlight, &t.RunPID, &lastRun, &pending, &created, &updated)
	if err != nil {
		return t, err
	}
	t.Phase, t.FailedFrom = task.Phase(phase), task.Phase(failed)
	t.RunInFlight = inFlight != 0
	t.CreatedAt, t.UpdatedAt = time.Unix(0, created), time.Unix(0, updated)
	for _, f := range []struct {
		src string
		dst any
	}{{repos, &t.AffectedRepos}, {urls, &t.PRURLs}, {pending, &t.Pending}, {pendingRepos, &t.PendingRepos}, {lastRun, &t.LastRun}} {
		if err := json.Unmarshal([]byte(f.src), f.dst); err != nil {
			return t, fmt.Errorf("decode task %d: %w", t.ID, err)
		}
	}
	return t, nil
}

func encode(t *task.Task) ([]any, error) {
	repos, err := json.Marshal(t.AffectedRepos)
	if err != nil {
		return nil, err
	}
	urls, err := json.Marshal(t.PRURLs)
	if err != nil {
		return nil, err
	}
	pending, err := json.Marshal(t.Pending)
	if err != nil {
		return nil, err
	}
	pendingRepos, err := json.Marshal(t.PendingRepos)
	if err != nil {
		return nil, err
	}
	lastRun, err := json.Marshal(t.LastRun)
	if err != nil {
		return nil, err
	}
	inFlight := 0
	if t.RunInFlight {
		inFlight = 1
	}
	return []any{t.ID, t.ThreadID, t.Title, t.Description, string(t.Phase), string(t.FailedFrom), t.SessionID,
		string(repos), t.Branch, string(urls), t.FixAttempts, t.AddendumN, string(pendingRepos), inFlight, t.RunPID, string(lastRun), string(pending),
		t.CreatedAt.UnixNano(), t.UpdatedAt.UnixNano()}, nil
}
