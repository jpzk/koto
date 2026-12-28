package main

import (
	"slices"
	"testing"

	"koto-protocol/pb"
)

// A job stays under the session that started it, a goal's too. A session the
// daemon does not list, only named by a goal or a job, is marked gone, so the
// client does not show it as one.
func TestBuildGroupsMarksGoneSessions(t *testing.T) {
	gs := buildGroups(map[string]*pb.GroupInfo{"g": {
		Running: true, Sessions: []string{"side", "goal-live", "goal-live-judge"},
		Jobs: []*pb.JobInfo{
			{Id: "a", Session: "goal-live", Status: "running"},
			{Id: "b", Session: "goal-live-judge", Status: "running"},
			{Id: "c", Session: "goal-old", Status: "done"},
			{Id: "d", Session: "default", Status: "running"},
		},
	}}, []*pb.GoalItem{
		{Group: "g", Name: "live", OriginSession: "side", Status: "running"},
		{Group: "g", Id: "0123456789ab", OriginSession: "removed", Status: "met"},
	})
	type want struct {
		gone        bool
		goals, jobs []string
	}
	wants := map[string]want{
		"":                {jobs: []string{"d"}},
		"side":            {goals: []string{"live"}},
		"goal-live":       {jobs: []string{"a"}},
		"goal-live-judge": {jobs: []string{"b"}},
		"goal-old":        {gone: true, jobs: []string{"c"}},
		"removed":         {gone: true, goals: []string{"0123456789ab"}}, // no name: the id, as its sessions
	}
	if len(gs) != 1 || len(gs[0].Sessions) != len(wants) {
		t.Fatalf("groups %+v, want one with %d sessions", gs, len(wants))
	}
	for _, s := range gs[0].Sessions {
		w, ok := wants[s.Name]
		var goals, jobs []string
		for _, g := range s.Goals {
			goals = append(goals, g.Name)
		}
		for _, j := range s.Jobs {
			jobs = append(jobs, j.ID)
		}
		if !ok || s.Gone != w.gone || !slices.Equal(goals, w.goals) || !slices.Equal(jobs, w.jobs) {
			t.Errorf("session %q: gone %v goals %v jobs %v, want %+v", s.Name, s.Gone, goals, jobs, w)
		}
	}
}
