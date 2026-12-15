package shell

// settleGoals marks every goal in the tree as met, so no goal spinner
// animates. The mock backend's goals are running, and a running goal's
// spinner asks for frames for as long as it runs: at-rest checks settle
// the goals first.
func (h *harness) settleGoals() {
	h.t.Helper()
	for _, g := range h.app.groups {
		for _, s := range g.sessions {
			for i := range s.s.Goals {
				s.s.Goals[i].Status = "met"
			}
		}
	}
	h.tt.Frame()
}
