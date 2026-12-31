package main

// Streams that are open while their client loses its login or part of its
// grant: real TLS, credential files, interceptors and handlers. Only the
// guest's end of the shell is a stand-in.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"koto-protocol/pb"
)

type recheckRig struct {
	t     *testing.T
	creds string
	addr  string
}

func newRecheckRig(t *testing.T) *recheckRig {
	inboxRig(t)
	r := &recheckRig{t: t, creds: filepath.Join(HERE, "creds")}
	if err := pkiInit(r.creds, []string{"DNS:koto-daemon"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := serverTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)),
		grpc.ChainUnaryInterceptor(authUnary), grpc.ChainStreamInterceptor(authStream))
	pb.RegisterKotoServer(srv, &kotoServer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	r.addr = l.Addr().String()
	return r
}

func (r *recheckRig) client(name, role string) pb.KotoClient {
	r.t.Helper()
	tok, err := pkiClient(r.creds, name, []string{role})
	if err != nil {
		r.t.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(r.creds, "client-"+name+".crt"), filepath.Join(r.creds, "client-"+name+".key"))
	if err != nil {
		r.t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(r.read("ca.crt")))
	cc, err := grpc.NewClient(r.addr, grpc.WithPerRPCCredentials(tokenCreds{tok}),
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: "koto-daemon",
			Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { cc.Close() })
	return pb.NewKotoClient(cc)
}

func (r *recheckRig) read(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.creds, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

// write replaces a file whole, as koto's own commands do.
func (r *recheckRig) write(name, body string) {
	r.t.Helper()
	tmp := filepath.Join(r.creds, ".tmp-"+name)
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(r.creds, name)); err != nil {
		r.t.Fatal(err)
	}
}

// tokens edits one entry of tokens.json; a nil role list deletes it.
func (r *recheckRig) tokens(name string, roles []string) {
	r.t.Helper()
	m := map[string]map[string]any{}
	if err := json.Unmarshal([]byte(r.read("tokens.json")), &m); err != nil {
		r.t.Fatal(err)
	}
	if roles == nil {
		delete(m, name)
	} else {
		delete(m[name], "role")
		m[name]["roles"] = roles
	}
	b, _ := json.Marshal(m)
	r.write("tokens.json", string(b))
}

func (r *recheckRig) delist(name string) {
	var keep []string
	for _, l := range strings.Split(r.read("clients.allow"), "\n") {
		if !strings.HasSuffix(l, " "+name) {
			keep = append(keep, l)
		}
	}
	r.write("clients.allow", strings.Join(keep, "\n"))
}

// recheckGuest answers for the VM of tg and keeps what was typed.
type recheckGuest struct {
	mu  sync.Mutex
	got []string
}

func (g *recheckGuest) typed(s string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.got, s)
}

func newRecheckGuest(t *testing.T) *recheckGuest {
	g := &recheckGuest{}
	ln := fakeFC(t, "tg", func(_ int, c net.Conn) {
		defer c.Close()
		if fcReadFrame(c, fcFrameMaxHost, &pb.AgentRequest{}) != nil {
			return
		}
		for {
			f := &pb.AgentFrame{}
			if fcReadFrame(c, fcFrameMaxHost, f) != nil {
				return
			}
			g.mu.Lock()
			g.got = append(g.got, string(f.GetInput()))
			g.mu.Unlock()
			_ = fcWriteFrame(c, &pb.AgentFrame{Kind: &pb.AgentFrame_Data{Data: f.GetInput()}})
		}
	})
	fcMu.Lock()
	prev, had := fcVMs["tg"]
	fcVMs["tg"] = &fcVM{pid: os.Getpid()}
	fcMu.Unlock()
	t.Cleanup(func() {
		ln.Close()
		fcMu.Lock()
		defer fcMu.Unlock()
		if had {
			fcVMs["tg"] = prev
		} else {
			delete(fcVMs, "tg")
		}
	})
	return g
}

func shellOpenMsg() *pb.ShellInput {
	return &pb.ShellInput{Group: "tg", Input: &pb.ShellInput_Open{Open: &pb.ShellOpen{Cols: 80, Rows: 24}}}
}

func shellTyped(s string) *pb.ShellInput {
	return &pb.ShellInput{Group: "tg", Input: &pb.ShellInput_Data{Data: []byte(s)}}
}

// An open shell takes no input any more once its client is revoked, however
// often it types, and ends. Another client's shell goes on.
func TestStreamInputIsAskedAgain(t *testing.T) {
	r := newRecheckRig(t)
	g := newRecheckGuest(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cases := []struct {
		name string
		take func(name string)
		want codes.Code
	}{
		{"token-deleted", func(n string) { r.tokens(n, nil) }, codes.Unauthenticated},
		{"cert-delisted", r.delist, codes.Unauthenticated},
		{"role-changed", func(n string) { r.tokens(n, []string{"nothing"}) }, codes.PermissionDenied},
		{"late-request", func(n string) { r.tokens(n, nil) }, codes.Unauthenticated},
		{"untouched", nil, codes.OK},
	}
	streams := make([]pb.Koto_AttachShellClient, len(cases))
	for i, c := range cases {
		cl := r.client(c.name, "dev")
		r.write("acl.json", `{"dev":{"attach_shell":["tg"]},"nothing":{}}`)
		st, err := cl.AttachShell(ctx)
		if err != nil {
			t.Fatal(err)
		}
		streams[i] = st
		if c.name == "late-request" {
			// Wait until the daemon has admitted it, then send nothing yet.
			for streamsOf(c.name) == 0 {
				if ctx.Err() != nil {
					t.Fatal("the stream never opened")
				}
				time.Sleep(5 * time.Millisecond)
			}
			continue
		}
		_ = st.Send(shellOpenMsg())
		_ = st.Send(shellTyped(c.name + " before"))
		if f, err := st.Recv(); err != nil || string(f.Chunk) != c.name+" before" {
			t.Fatalf("%s: the shell does not work before: %v %v", c.name, f, err)
		}
	}
	for _, c := range cases {
		if c.take != nil {
			c.take(c.name)
		}
	}
	// Input more often than aclStreamRecheck, for longer than that.
	for end := time.Now().Add(aclStreamRecheck + time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		for i, c := range cases {
			if c.name != "late-request" {
				_ = streams[i].Send(shellTyped(c.name + " soon"))
			}
		}
	}
	for i, c := range cases {
		if c.name == "late-request" {
			_ = streams[i].Send(shellOpenMsg())
		}
		_ = streams[i].Send(shellTyped(c.name + " after"))
	}
	for i, c := range cases {
		var err error
		for err == nil {
			var f *pb.ShellFrame
			f, err = streams[i].Recv()
			if err == nil && string(f.Chunk) == c.name+" after" {
				break
			}
		}
		if status.Code(err) != c.want {
			t.Errorf("%s: ended with %v, want %v", c.name, err, c.want)
		}
		if got := g.typed(c.name + " after"); got != (c.want == codes.OK) {
			t.Errorf("%s: input after the change reached the guest: %v", c.name, got)
		}
	}
}

func streamsOf(name string) int {
	streamMu.Lock()
	defer streamMu.Unlock()
	return streamCount[name]
}

var recheckStateLoop sync.Once

// A stream that shows several groups filters by the grant it opened with. When
// that grant covers other groups now, the stream ends and shows nothing more.
func TestStreamEndsWhenItsGroupsChange(t *testing.T) {
	recheckStateLoop.Do(func() { go stateWatchLoop() })
	r := newRecheckRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	type watch struct {
		who, stream string
		recv        func() (proto.Message, error)
		late        bool // showed peer after the change
		err         error
	}
	var watches []*watch
	var clients []pb.KotoClient
	who := []string{"all-acl", "list-acl", "all-role", "untouched"}
	for _, n := range who {
		role := n
		if n == "all-role" {
			role = "wide"
		}
		clients = append(clients, r.client(n, role))
	}
	const before = `{"all-acl":{"*":"*"},"list-acl":{"*":["tg","peer"]},"wide":{"*":"*"},"narrow":{"*":["tg"]},"untouched":{"*":"*"}}`
	const after = `{"all-acl":{"*":["tg"]},"list-acl":{"*":["tg"]},"wide":{"*":"*"},"narrow":{"*":["tg"]},"untouched":{"*":"*"}}`
	r.write("acl.json", before)
	for i, n := range who {
		logs, err1 := clients[i].SubscribeLogs(ctx, &pb.LogsReq{})
		inbox, err2 := clients[i].WatchInbox(ctx, &pb.InboxReq{})
		state, err3 := clients[i].WatchState(ctx, &pb.WatchReq{})
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatal(err1, err2, err3)
		}
		watches = append(watches,
			&watch{who: n, stream: "SubscribeLogs", recv: func() (proto.Message, error) { return logs.Recv() }},
			&watch{who: n, stream: "WatchInbox", recv: func() (proto.Message, error) { return inbox.Recv() }},
			&watch{who: n, stream: "WatchState", recv: func() (proto.Message, error) { return state.Recv() }})
	}
	// Each stream has shown something, so each filter is made.
	emitLogfG("egress", "tg", "info", "first line")
	for _, w := range watches {
		if _, err := w.recv(); err != nil {
			t.Fatalf("%s %s: %v", w.who, w.stream, err)
		}
	}
	r.write("acl.json", after)
	r.tokens("all-role", []string{"narrow"})
	time.Sleep(aclStreamRecheck + 500*time.Millisecond)

	emitLogfG("egress", "peer", "info", "late-news")
	inboxAddNotification("peer", "normal", "", "late-news", "b", "guest")
	// tg changes too: WatchState reads acl.json for each frame, so a stream that
	// may show only tg has nothing to send, and nothing to end with, until then.
	for g, model := range map[string]string{"peer": "late-news", "tg": "own-news"} {
		p := filepath.Join(vol(g), ".cs")
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "config.json"), []byte(`{"provider":"claudesdk","model":"`+model+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, w := range watches {
		wg.Go(func() {
			for !w.late && w.err == nil {
				var m proto.Message
				if m, w.err = w.recv(); w.err == nil {
					b, _ := protojson.Marshal(m)
					w.late = strings.Contains(string(b), "late-news")
				}
			}
		})
	}
	wg.Wait()
	for _, w := range watches {
		if w.who == "untouched" {
			if !w.late {
				t.Errorf("%s %s: ended with %v, its grant did not change", w.who, w.stream, w.err)
			}
		} else if w.late || status.Code(w.err) != codes.Aborted {
			t.Errorf("%s %s: showed the other group: %v, ended with %v, want Aborted", w.who, w.stream, w.late, w.err)
		}
	}
}
