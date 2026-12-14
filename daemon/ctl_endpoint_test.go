package main

import (
	"strings"
	"testing"

	"koto-protocol/pb"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// Every caller-session field the endpoint binds must exist as a string field
// of its verb's message, or ctlBindEndpoint would refuse every request of
// that verb on a per-session endpoint.
func TestCtlEndpointFieldsExist(t *testing.T) {
	oneof := (&pb.CtlRequest{}).ProtoReflect().Descriptor().Oneofs().ByName("cmd")
	for verb, field := range ctlCallerSessionField {
		fd := oneof.Fields().ByName(protoreflect.Name(verb))
		if fd == nil {
			t.Errorf("verb %s not in CtlRequest", verb)
			continue
		}
		f := fd.Message().Fields().ByName(protoreflect.Name(field))
		if f == nil || f.Kind() != protoreflect.StringKind {
			t.Errorf("%s.%s is not a string field", verb, field)
		}
	}
}

// endpoint_session is outside the cmd oneof: a JSON line can never set it,
// neither as a key of the verb nor as a verb of its own.
func TestCtlEndpointNotJSONReachable(t *testing.T) {
	for _, l := range []string{
		`{"cmd":"goal_set","text":"t","criteria":"c","endpoint_session":"chat2"}`,
		`{"cmd":"endpoint_session"}`,
	} {
		if req, err := ctlRequestFromJSON([]byte(l)); err == nil {
			t.Errorf("%s parsed: %v", l, req)
		}
	}
}

func bindJSON(t *testing.T, ep, line string) (*pb.CtlRequest, error) {
	t.Helper()
	req, err := ctlRequestFromJSON([]byte(line))
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	req.EndpointSession = ep
	return req, ctlBindEndpoint(req)
}

// The binding table: omitted -> filled from the endpoint, equal (any
// spelling of default) -> accepted, different -> refused. Legacy (no
// endpoint) and target-session fields are untouched.
func TestCtlBindEndpoint(t *testing.T) {
	cases := []struct {
		ep, line string
		get      func(*pb.CtlRequest) string
		want     string
		refused  bool
	}{
		{"chat2", `{"cmd":"goal_set","text":"t","criteria":"c"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "chat2", false},
		{"default", `{"cmd":"goal_set","text":"t","criteria":"c"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "default", false},
		{"chat2", `{"cmd":"goal_set","text":"t","criteria":"c","session":"chat2"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "chat2", false},
		{"default", `{"cmd":"goal_set","text":"t","criteria":"c","session":"-"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "default", false},
		{"chat2", `{"cmd":"goal_set","text":"t","criteria":"c","session":"chat3"}`, nil, "", true},
		{"chat2", `{"cmd":"goal_set","text":"t","criteria":"c","session":"default"}`, nil, "", true},
		{"default", `{"cmd":"goal_set","text":"t","criteria":"c","session":"chat2"}`, nil, "", true},
		{"chat2", `{"cmd":"goal_set","text":"t","criteria":"c","session":"bad name"}`, nil, "", true},
		{"", `{"cmd":"goal_set","text":"t","criteria":"c","session":"chat3"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "chat3", false},
		{"", `{"cmd":"goal_set","text":"t","criteria":"c"}`, func(r *pb.CtlRequest) string { return r.GetGoalSet().GetSession() }, "", false},
		{"chat2", `{"cmd":"notify","title":"dA=="}`, func(r *pb.CtlRequest) string { return r.GetNotify().GetSession() }, "chat2", false},
		{"chat2", `{"cmd":"job_done","id":"j","session":"chat3"}`, nil, "", true},
		{"chat2", `{"cmd":"send","group":"g","session":"other","msg":"m"}`, func(r *pb.CtlRequest) string {
			return r.GetSend().GetSession() + "|" + r.GetSend().GetFromSession()
		}, "other|chat2", false},
		{"chat2", `{"cmd":"goal_steer","group":"g","name":"n","text":"m","from_session":"x"}`, nil, "", true},
		{"chat2", `{"cmd":"list"}`, nil, "", false},
		{"bad name", `{"cmd":"list"}`, nil, "", true},
	}
	for _, c := range cases {
		req, err := bindJSON(t, c.ep, c.line)
		if c.refused {
			if err == nil {
				t.Errorf("ep=%q %s: accepted, want refused", c.ep, c.line)
			}
			continue
		}
		if err != nil {
			t.Errorf("ep=%q %s: %v", c.ep, c.line, err)
			continue
		}
		if c.get != nil {
			if got := c.get(req); got != c.want {
				t.Errorf("ep=%q %s: got %q, want %q", c.ep, c.line, got, c.want)
			}
		}
	}
}

// End to end through ctlDispatchPB: the endpoint session is the origin even
// when another named session is busy (the legacy inference would pick it),
// the default endpoint pins the default origin, and a mismatching JSON
// session is refused without creating a goal.
func TestCtlGoalSetViaEndpoint(t *testing.T) {
	const g = "orig-endpoint"
	goalOriginSetup(t, g)
	for _, s := range []string{"chat2", "chat3"} {
		registerSession(g, s)
	}
	withTurnFn(func(_, _, _ string) error { return nil }, func() {
		undo := markBusy(t, g, "chat2")
		defer undo()
		set := func(ep, name, sess string) *pb.CtlResponse {
			line := `{"cmd":"goal_set","name":"` + name + `","text":"t","criteria":"1. c","plan":true`
			if sess != "" {
				line += `,"session":"` + sess + `"`
			}
			req, err := ctlRequestFromJSON([]byte(line + "}"))
			if err != nil {
				t.Fatal(err)
			}
			req.EndpointSession = ep
			return ctlDispatchPB(g, req)
		}
		for _, c := range []struct{ ep, name, sess, want string }{
			{"chat3", "epa", "", "chat3"},
			{"default", "epb", "", ""},
			{"chat3", "epc", "chat3", "chat3"},
			{"", "epd", "", "chat2"}, // legacy: #210 inference unchanged
		} {
			resp := set(c.ep, c.name, c.sess)
			if !resp.GetOk() {
				t.Fatalf("%s: %v", c.name, resp.GetError())
			}
			it := waitGoalByName(t, g, c.name)
			if it.OriginSession != c.want {
				t.Errorf("%s: origin %q, want %q", c.name, it.OriginSession, c.want)
			}
			if _, err := goalCancel(g, it.Name); err != nil {
				t.Fatal(err)
			}
			waitDriverIdle(t, it.ID)
		}
		resp := set("chat3", "epe", "chat2")
		if resp.GetOk() || !strings.Contains(resp.GetError(), "does not match this ctl endpoint") {
			t.Fatalf("mismatch accepted: %+v", resp)
		}
		for _, it := range goalList(g) {
			if it.Name == "epe" {
				t.Fatalf("refused goal_set still created %+v", it)
			}
		}
	})
}

func waitGoalByName(t *testing.T, g, name string) goalItem {
	t.Helper()
	for _, it := range goalList(g) {
		if it.Name == name {
			return waitGoalByID(t, it.ID, goalStatusAwaiting)
		}
	}
	t.Fatalf("no goal %q in %s", name, g)
	return goalItem{}
}
