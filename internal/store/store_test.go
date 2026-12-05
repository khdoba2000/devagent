package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"gitlab.com/barbertop/devagent/internal/task"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "d.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func TestRoundTrip(t *testing.T) {
	s, _ := open(t)
	in := task.Task{
		ThreadID: 55, Title: "t", Description: "d", Phase: task.Review, FailedFrom: task.PRDDraft,
		SessionID: "sid", AffectedRepos: []string{"backend", "mobile"}, Branch: "agent/T1-x",
		PRURLs: map[string]string{"backend": "https://gl/mr/1"}, FixAttempts: 2, AddendumN: 1, PendingRepos: []string{"web"},
		RunPID: 77, LastRun: &task.RunRecord{Name: "fix", Message: "m", Report: "r", Addendum: "a.md", Pending: []string{"p"}, Setup: true},
		RunInFlight: true, Pending: []string{"also x"},
	}
	want := in
	if err := s.Create(&in); err != nil {
		t.Fatal(err)
	}
	if in.ID == 0 {
		t.Fatal("no id")
	}
	got, err := s.Get(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatal("times not set")
	}
	want.ID, want.CreatedAt, want.UpdatedAt = in.ID, got.CreatedAt, got.UpdatedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	got.Phase = task.Done
	got.Pending = nil
	if err := s.Save(got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.ByThread(55)
	if again.Phase != task.Done || len(again.Pending) != 0 {
		t.Fatalf("save lost: %+v", again)
	}
}

func TestByThreadNotFound(t *testing.T) {
	s, _ := open(t)
	if _, err := s.ByThread(9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err %v", err)
	}
}

func TestActive(t *testing.T) {
	s, _ := open(t)
	for i, p := range []task.Phase{task.Clarify, task.Done, task.Cancelled, task.Failed, task.Review} {
		x := task.Task{ThreadID: i + 1, Phase: p}
		if err := s.Create(&x); err != nil {
			t.Fatal(err)
		}
	}
	act, err := s.Active()
	if err != nil {
		t.Fatal(err)
	}
	var ph []task.Phase
	for _, a := range act {
		ph = append(ph, a.Phase)
	}
	if !reflect.DeepEqual(ph, []task.Phase{task.Clarify, task.Failed, task.Review}) {
		t.Fatalf("got %v", ph)
	}
}

func TestReopenKeepsData(t *testing.T) {
	s, p := open(t)
	x := task.Task{ThreadID: 3, Phase: task.Clarify, Title: "keep"}
	_ = s.Create(&x)
	if err := s.LogMessage(x.ID, "owner", "hello"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.Get(x.ID)
	if err != nil || got.Title != "keep" {
		t.Fatalf("%+v %v", got, err)
	}
}
