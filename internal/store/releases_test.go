package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/release"
)

func TestReleases(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ActiveRelease(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	r := release.Release{ThreadID: 7, TaskID: 3, Status: release.Drafting}
	if err := s.CreateRelease(&r); err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.Runs == nil || r.CreatedAt.IsZero() || !r.TaggedAt.IsZero() {
		t.Fatalf("%+v", r)
	}
	tagged := time.Now()
	r.Status, r.Version, r.Branch, r.PRURL, r.Tag, r.TaggedAt = release.Building, "1.7.9+73", "release/v1.7.9+73", "https://gh/pr/1", "v1.7.9+73", tagged
	r.Runs["ios-release.yml"] = release.Run{ID: 5, URL: "u", Status: "completed", Conclusion: "success", Started: true, Reported: true}
	if err := s.SaveRelease(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActiveRelease()
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != r.ID || got.ThreadID != 7 || got.TaskID != 3 || got.Version != "1.7.9+73" || got.Branch != r.Branch ||
		got.PRURL != r.PRURL || got.Tag != r.Tag || !got.TaggedAt.Equal(time.Unix(0, tagged.UnixNano())) ||
		got.Runs["ios-release.yml"] != r.Runs["ios-release.yml"] {
		t.Fatalf("%+v", got)
	}
	got.Status = release.Done
	if err := s.SaveRelease(got); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActiveRelease(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("done release still active: %v", err)
	}
	if err := s.SaveRelease(release.Release{ID: 99, Status: release.Done}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("save missing: %v", err)
	}
}
