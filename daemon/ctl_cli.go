package main

// ctl_cli.go — `koto ctl`: host-side CLI client for the daemon's gRPC API.
//
// This is the integration surface for coding agents (claude code, or any
// framework with a shell tool): every verb is one process invocation that
// prints JSON to stdout and exits. Auth is the same mTLS + bearer token the
// TUI uses; mint a dedicated identity with
//
//   make pki-client NAME=agent ROLE=agent
//
// The identity's role(s) are enforced server-side by the ACL (acl.go): each
// verb-on-group call is checked against the role's grants, so a leaked agent
// token can do only what creds/acl.json lets its role do — nothing here
// widens that. A verb the role lacks comes back as a PermissionDenied rpc
// error (exit 1), the same as any other client.
//
// Endpoint + creds resolve from env, defaulting to a `creds/` dir under the
// current working directory (agents run from the project root):
//
//   KOTO_ADDR        dial target            (default 127.0.0.1:8443)
//   KOTO_CREDS_DIR   PKI directory          (default ./creds)
//   KOTO_CLIENT      identity name          (default agent; `koto image` and
//                       `koto spawn --image` default to the admin `tui`) — resolves
//                       client-<name>.{crt,key} + token-<name> in CREDS_DIR
//   KOTO_CERT/KEY/CA/TOKEN  individual overrides (TOKEN is the value)
//   KOTO_SERVER_NAME TLS server-name override for off-SAN dial targets
//
// Output contract: unary verbs print the full response as one protojson line
// (snake_case fields, same shapes the TUI consumes); `tail` prints one event
// per line forever; `ask` prints the response text plainly (or events as
// JSON with -json). Exit 0 = ok, 1 = daemon said ok:false or transport
// error, 2 = usage.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"koto-protocol/pb"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const ctlUsage = `usage: koto ctl <verb> [flags] [args]

group lifecycle
  list                                     all groups + state
  spawn [-provider P] [-model M] <group>   create/start a group
  stop | interrupt | destroy | restart | clear  <group>
  drain [-session S] <group>               discard the queued prompts
                                           (VM, conversation and the
                                            in-flight turn untouched)

conversation
  send <group> <msg...>        enqueue a message, return immediately ("-" = stdin)
  steer [-session S] <group> <msg...>
                               interrupt the running turn of that session and
                               run msg next, ahead of anything queued
  ask  [-timeout D] [-json] <group> <msg...>
                               send + stream the reply, exit at turn end
  history [-limit N] [-before TS] <group>

config
  config <group>                           print effective config (no flags = read)
  config <group> [-model M] [-provider P] [-network none|wan|lan|full]
         [-size small|medium|large|xlarge] [-root yes|no] [-effort E] [-ports P]
         [-autostart yes|no] [-allow "a,b,c"]
                                           set keys ("" clears a key)
  config <group> -mode yolo|confirm|plan [-session S]
                                           permission mode of one session

streams
  metrics [group [session]]
  resources                                host-side disk/mem/cpu per group
                                           + fleet rollup (admin)
  tail   [-since N] <group>                group event stream
  logs                                     daemon's own log stream
  watch                                    group-state snapshots on change
  jobs [group]                             ls background jobs (cs-job), fresh
                                           from the guest; no group = all
  job-logs [-tail N] <group> <id>          one job's metadata + output tail
  job-tail [-tail N] <group> <id>          follow a job's output live (^C stops)
  sched list [group] | add <group> <cron...> <msg...> | del|on|off|run <id>
  goal set [-max N] [-plan=no] [-name x] <group> <goal> :: <criteria>
                                           set a goal (plan-first by default:
                                           one planning turn, then waits for
                                           "goal approve" before executing)
  goal list [group] | approve|pause|interrupt|resume|cancel <group>
                                           (interrupt = pause now, aborting
                                           the in-flight goal turn)
  goal steer <group> [name=<run>] <text>   durable operator steer: the run's
                                           next iteration reads it as
                                           OPERATOR STEER, a running turn
                                           live now (operator-only)
  goal redirect <group> [name=<run>] <text>
                                           abort the running turn and start
                                           the next iteration now, this
                                           steer on top (operator-only)
  goal amend <group> [name=<run>] [text=<goal>] [criteria=<c>] [max=<n>]
                                           versioned edit of the run's spec;
                                           the judge reads the latest
                                           version (operator-only)

shared shell
  shell <group> [session]                  attach an interactive terminal to
                                           the group's microVM (default tmux
                                           session "koto-shell" = the default
                                           chat session's shell; a named chat
                                           session's is "koto-shell-<name>" —
                                           the same one that session's agent
                                           joins via its Bash tool); ctrl-]
                                           detaches without ending the session

admin role only
  runscript [-raw] <group> <script...>     run a POSIX script in the group's
                                           microVM as node ("-" = stdin);
                                           output streams live to stdout
  acl get                                  print the ACL document
  acl set <role> <verb>[:<groups>] ...     replace a role's grants
                                           groups = comma list or "*" (default "*")
                                           e.g. acl set ops stop:ghost restart:ghost list
  acl del <role>                           remove a role
  budget [set|unset|price ...]              operator budget (admin-only; see koto budget --help)
  mcp [ls|show|add|rm|allow|deny|grant|revoke|rate|effective ...]
                                           MCP connection registry (admin-only; see koto ctl mcp --help)

env: KOTO_ADDR (127.0.0.1:8443), KOTO_CREDS_DIR (./creds, else
     $KOTO_HOME/creds, else /var/lib/koto/creds — the installed default),
     KOTO_CLIENT (agent; koto image / koto spawn --image: tui),
     KOTO_CERT/KEY/CA/TOKEN, KOTO_SERVER_NAME
`

func ctlEnvOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func ctlFatal(code int, format string, a ...any) {
	fmt.Fprintf(os.Stderr, "koto ctl: "+format+"\n", a...)
	os.Exit(code)
}

// ctlCredsDir resolves where the client PKI lives: explicit KOTO_CREDS_DIR,
// else ./creds when it exists (dev clone, the historical default), else the
// installed-mode locations ($KOTO_HOME/creds, /var/lib/koto/creds). The bare
// "creds" fallback keeps the historical error text when nothing exists.
func ctlCredsDir() string {
	if v := os.Getenv("KOTO_CREDS_DIR"); v != "" {
		return v
	}
	if _, err := os.Stat("creds"); err == nil {
		return "creds"
	}
	if h := os.Getenv("KOTO_HOME"); h != "" {
		return filepath.Join(h, "creds")
	}
	if _, err := os.Stat("/var/lib/koto/creds"); err == nil {
		return "/var/lib/koto/creds"
	}
	return "creds"
}

// Client identity defaults. `koto ctl` is the agent-facing surface and keeps
// the least-privilege `agent` identity. The operator-facing admin subcommands
// (`koto image`, `koto spawn --image`) call admin-only rpcs, so they default
// to the admin identity `tui` that `koto tui` uses; access stays gated by the
// file permissions on creds/token-tui + client-tui.key, exactly like the TUI.
// An explicit KOTO_CLIENT always wins.
const (
	ctlDefaultIdentity      = "agent"
	ctlAdminIdentity        = "tui"
	imageCliDefaultIdentity = ctlAdminIdentity
)

// ctlClientName resolves the identity: explicit KOTO_CLIENT, else def.
func ctlClientName(def string) string { return ctlEnvOr("KOTO_CLIENT", def) }

// spawnCliIdentity is the default identity for a spawn: top-level
// `koto spawn --image` is an operator command (image= is config_posture,
// admin-only); `koto ctl spawn` and an image-less spawn stay on agent.
func spawnCliIdentity(topLevel bool, image string) string {
	if topLevel && image != "" {
		return ctlAdminIdentity
	}
	return ctlDefaultIdentity
}

// ctlClient dials the daemon with the same mTLS+token scheme as the TUI
// (tui/daemon.go); kept separate because the TUI is its own module.
func ctlClient() pb.KotoClient { return ctlClientAs(ctlDefaultIdentity) }

// ctlClientAs dials as KOTO_CLIENT, else def. With the admin default a
// missing/unreadable token or key says so and names KOTO_CLIENT instead of
// surfacing later as a PermissionDenied for another identity.
func ctlClientAs(def string) pb.KotoClient {
	credsDir := ctlCredsDir()
	name := ctlClientName(def)
	hint := ""
	if def == ctlAdminIdentity {
		hint = fmt.Sprintf(" (this command runs as the admin client %q by default, like koto tui, and needs read access to %s; KOTO_CLIENT=<name> overrides)", ctlAdminIdentity, credsDir)
	}
	if os.Getenv("KOTO_TOKEN") == "" {
		tok := filepath.Join(credsDir, "token-"+name)
		f, err := os.Open(tok)
		if err != nil {
			if hint != "" {
				ctlFatal(1, "no token for client %q: %s missing or unreadable: %v%s", name, tok, err, hint)
			}
			ctlFatal(1, "no token: set KOTO_TOKEN or provide %s (mint with `make pki-client NAME=%s ROLE=agent`)", tok, name)
		}
		f.Close()
	}
	c, err := newKotoClient(credsDir, name, ctlEnvOr("KOTO_ADDR", "127.0.0.1:8443"))
	if err != nil {
		ctlFatal(1, "%v%s", err, hint)
	}
	return c
}

// newKotoClient builds a gRPC client for the daemon from a creds dir and a
// client identity. Shared by ctlClient (which wraps errors in ctlFatal) and
// the setup wizard's smoke test (which retries). KOTO_CERT/KEY/CA/TOKEN and
// KOTO_SERVER_NAME still override individual pieces.
func newKotoClient(credsDir, name, addr string) (pb.KotoClient, error) {
	certPath := ctlEnvOr("KOTO_CERT", filepath.Join(credsDir, "client-"+name+".crt"))
	keyPath := ctlEnvOr("KOTO_KEY", filepath.Join(credsDir, "client-"+name+".key"))
	caPath := ctlEnvOr("KOTO_CA", filepath.Join(credsDir, "ca.crt"))

	token := os.Getenv("KOTO_TOKEN")
	if token == "" {
		b, err := os.ReadFile(filepath.Join(credsDir, "token-"+name))
		if err != nil {
			return nil, fmt.Errorf("no token: %v", err)
		}
		token = strings.TrimSpace(string(b))
	}

	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("client cert: %v", err)
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("ca: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("ca %s: no certificates parsed", caPath)
	}
	tcfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS13,
	}
	if sn := os.Getenv("KOTO_SERVER_NAME"); sn != "" {
		tcfg.ServerName = sn
	}

	cc, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(credentials.NewTLS(tcfg)),
		grpc.WithPerRPCCredentials(tokenCreds{token}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("dial: %v", err)
	}
	return pb.NewKotoClient(cc), nil
}

// tokenCreds attaches the bearer token to every RPC (same shape as the TUI's).
type tokenCreds struct{ token string }

func (t tokenCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + t.token}, nil
}
func (tokenCreds) RequireTransportSecurity() bool { return true }

// ctlPrint marshals a unary response to one protojson line and exits 1 when
// the daemon reported ok:false (the in-band application-error contract).
func ctlPrint(msg proto.Message, err error) {
	if err != nil {
		ctlFatal(1, "rpc: %v", err)
	}
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		ctlFatal(1, "marshal: %v", err)
	}
	fmt.Println(string(b))
	var probe struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &probe) == nil && !probe.OK {
		ctlFatal(1, "daemon: %s", probe.Error)
	}
}

func ctlCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// ctlBootMargin is how much longer than the guest-agent boot wait a
// boot-triggering verb's client deadline runs. Spawn returns only once the VM
// is up, and before the agent wait even begins the daemon may build tools.img
// and a fresh sys.img for the first group on an image (tens of seconds on an
// idle host, minutes on a loaded one). 5m matches the TUI's spawnTimeout
// (tui/daemon.go), which was sized for exactly that.
const ctlBootMargin = 5 * time.Minute

// ctlBootTimeout is the client deadline for verbs that boot a VM (spawn,
// restart). With the flat 30s of ctlCtx, a slow boot cancelled the CLI
// ("rpc: DeadlineExceeded") before the daemon's own boot wait gave up, so the
// caller never saw the real error. The CLI reads KOTO_AGENT_BOOT_TIMEOUT from
// its own environment (export the daemon's value to cover a raised one);
// unset, it is the 30s default plus the margin.
func ctlBootTimeout() time.Duration {
	d, _ := agentBootTimeoutFromEnv()
	return d + ctlBootMargin
}

// ctlBootVerbs are the ctl verbs whose RPC blocks on a VM boot.
var ctlBootVerbs = map[string]bool{"spawn": true, "restart": true}

// ctlVerbTimeout is the client deadline for verb: boot verbs get
// ctlBootTimeout, everything else keeps the flat 30s.
func ctlVerbTimeout(verb string) time.Duration {
	if ctlBootVerbs[verb] {
		return ctlBootTimeout()
	}
	return 30 * time.Second
}

func ctlBootCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), ctlBootTimeout())
}

// ctlMsgArg joins trailing args into the message; a lone "-" reads stdin so
// agents can pipe long prompts without shell-quoting pain.
// ctlStdinMax bounds `-` (read the message from stdin) (audit 2026-09-11
// L163). The whole of stdin was read, converted to a string and trimmed —
// three large copies — before any RPC started, so the daemon's own
// message-size limit could not protect this process: by the time it would
// apply, the ctl client has already paid. A megabyte matches sendMsgMax, which
// is what the daemon will accept anyway, so anything past it was never going
// to be sent.
const ctlStdinMax = 1 << 20

func ctlMsgArg(args []string) string {
	if len(args) == 1 && args[0] == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, ctlStdinMax+1))
		if err != nil {
			ctlFatal(1, "stdin: %v", err)
		}
		if len(b) > ctlStdinMax {
			ctlFatal(2, "stdin is larger than %d bytes, which is more than the daemon accepts for one message", ctlStdinMax)
		}
		return strings.TrimRight(string(b), "\n")
	}
	return strings.Join(args, " ")
}

func ctlCliMain(args []string) {
	if len(args) < 1 {
		fmt.Fprint(os.Stderr, ctlUsage)
		os.Exit(2)
	}
	verb, rest := args[0], args[1:]

	// Group-only verbs share one shape.
	groupVerb := func(call func(context.Context, pb.KotoClient, string) (proto.Message, error)) {
		if len(rest) != 1 {
			ctlFatal(2, "usage: koto ctl %s <group>", verb)
		}
		cl := ctlClient()
		// restart boots a VM: it needs the boot deadline, not the flat 30s.
		ctx, cancel := context.WithTimeout(context.Background(), ctlVerbTimeout(verb))
		defer cancel()
		msg, err := call(ctx, cl, rest[0])
		ctlPrint(msg, err)
	}

	switch verb {
	case "list":
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.List(ctx, &pb.ListReq{})
		ctlPrint(resp, err)

	case "spawn":
		ctlSpawn(rest, false)

	case "send":
		fs := flag.NewFlagSet("send", flag.ExitOnError)
		session := fs.String("session", "", "chat session within the group (\"\" = default)")
		fs.Parse(rest)
		if fs.NArg() < 2 {
			ctlFatal(2, "usage: koto ctl send [-session S] <group> <msg...>")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Send(ctx, &pb.SendReq{Group: fs.Arg(0), Msg: ctlMsgArg(fs.Args()[1:]), Session: *session})
		ctlPrint(resp, err)

	case "steer":
		// Redirect one conversation: head-of-queue + interrupt (steer.go).
		fs := flag.NewFlagSet("steer", flag.ExitOnError)
		session := fs.String("session", "", "chat session within the group (\"\" = default)")
		queued := fs.Bool("queued", false, "promote the most recent QUEUED prompt of the session (msg, if given, must match it exactly)")
		fs.Parse(rest)
		if fs.NArg() < 2 && !(*queued && fs.NArg() == 1) {
			ctlFatal(2, "usage: koto ctl steer [-session S] <group> <msg...>\n       koto ctl steer -queued [-session S] <group> [msg...]")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		msg := ""
		if fs.NArg() > 1 {
			msg = ctlMsgArg(fs.Args()[1:])
		}
		resp, err := cl.Steer(ctx, &pb.SendReq{Group: fs.Arg(0), Msg: msg, Session: *session, Queued: *queued})
		ctlPrint(resp, err)

	case "ask":
		ctlAsk(rest)

	case "tail":
		fs := flag.NewFlagSet("tail", flag.ExitOnError)
		since := fs.Uint64("since", 0, "replay ring frames with seq > N before going live")
		fs.Parse(rest)
		if fs.NArg() != 1 {
			ctlFatal(2, "usage: koto ctl tail [-since N] <group>")
		}
		cl := ctlClient()
		stream, err := cl.SubscribeGroup(context.Background(), &pb.SubscribeReq{Group: fs.Arg(0), SinceSeq: *since})
		if err != nil {
			ctlFatal(1, "subscribe: %v", err)
		}
		ctlStreamJSON(func() (proto.Message, error) { return stream.Recv() })

	case "history":
		fs := flag.NewFlagSet("history", flag.ExitOnError)
		limit := fs.Int("limit", 0, "max events")
		before := fs.Float64("before", 0, "ts cursor (exclusive)")
		fs.Parse(rest)
		if fs.NArg() != 1 {
			ctlFatal(2, "usage: koto ctl history [-limit N] [-before TS] <group>")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.History(ctx, &pb.HistoryReq{Group: fs.Arg(0), Limit: int32(*limit), Before: *before})
		ctlPrint(resp, err)

	case "stop":
		groupVerb(func(ctx context.Context, cl pb.KotoClient, g string) (proto.Message, error) {
			return cl.Stop(ctx, &pb.GroupReq{Group: g})
		})
	case "interrupt":
		groupVerb(func(ctx context.Context, cl pb.KotoClient, g string) (proto.Message, error) {
			return cl.Interrupt(ctx, &pb.GroupReq{Group: g})
		})
	case "destroy":
		groupVerb(func(ctx context.Context, cl pb.KotoClient, g string) (proto.Message, error) {
			return cl.Destroy(ctx, &pb.GroupReq{Group: g})
		})
	case "restart":
		groupVerb(func(ctx context.Context, cl pb.KotoClient, g string) (proto.Message, error) {
			return cl.Restart(ctx, &pb.GroupReq{Group: g})
		})
	case "drain":
		// The backlog only, never the running turn: that is `interrupt`.
		fs := flag.NewFlagSet("drain", flag.ExitOnError)
		session := fs.String("session", "", "drain only this chat session (\"-\" or \"default\" = the default session); omit for every session in the group")
		fs.Parse(rest)
		if fs.NArg() != 1 {
			ctlFatal(2, "usage: koto ctl drain [-session S] <group>")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Drain(ctx, &pb.GroupReq{Group: fs.Arg(0), Session: *session})
		ctlPrint(resp, err)

	case "clear":
		fs := flag.NewFlagSet("clear", flag.ExitOnError)
		session := fs.String("session", "", "clear only this chat session (\"-\" or \"default\" = the default session); omit for the whole group")
		fs.Parse(rest)
		if fs.NArg() != 1 {
			ctlFatal(2, "usage: koto ctl clear [-session S] <group>")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Clear(ctx, &pb.GroupReq{Group: fs.Arg(0), Session: *session})
		ctlPrint(resp, err)

	case "jobs":
		g := ""
		if len(rest) == 1 {
			g = rest[0]
		} else if len(rest) > 1 {
			ctlFatal(2, "usage: koto ctl jobs [group]")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Jobs(ctx, &pb.JobsReq{Group: g})
		ctlPrint(resp, err)

	case "job-logs":
		fs := flag.NewFlagSet("job-logs", flag.ExitOnError)
		tail := fs.Int64("tail", 0, "output bytes from the end (default 4096, max 65536)")
		fs.Parse(rest)
		if fs.NArg() != 2 {
			ctlFatal(2, "usage: koto ctl job-logs [-tail N] <group> <id>")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.JobLogs(ctx, &pb.JobLogsReq{Group: fs.Arg(0), Id: fs.Arg(1), Tail: *tail})
		ctlPrint(resp, err)

	case "job-tail":
		fs := flag.NewFlagSet("job-tail", flag.ExitOnError)
		tail := fs.Int64("tail", 0, "initial window bytes (default 65536)")
		fs.Parse(rest)
		if fs.NArg() != 2 {
			ctlFatal(2, "usage: koto ctl job-tail [-tail N] <group> <id>")
		}
		cl := ctlClient()
		stream, err := cl.JobTail(context.Background(), &pb.JobTailReq{Group: fs.Arg(0), Id: fs.Arg(1), Tail: *tail})
		if err != nil {
			ctlFatal(1, "job-tail: %v", err)
		}
		for {
			ev, rerr := stream.Recv()
			if rerr != nil {
				ctlFatal(1, "stream: %v", rerr)
			}
			switch ev.Event {
			case "data":
				os.Stdout.Write(ev.Chunk)
			case "end":
				return
			case "error":
				ctlFatal(1, "%s", ev.Error)
			}
		}

	case "metrics":
		g, s := "", ""
		switch len(rest) {
		case 0:
		case 1:
			g = rest[0]
		case 2:
			g, s = rest[0], rest[1]
		default:
			ctlFatal(2, "usage: koto ctl metrics [group [session]]")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Metrics(ctx, &pb.MetricsReq{Group: g, Session: s})
		ctlPrint(resp, err)

	case "resources":
		if len(rest) != 0 {
			ctlFatal(2, "usage: koto ctl resources")
		}
		cl := ctlClient()
		ctx, cancel := ctlCtx()
		defer cancel()
		resp, err := cl.Resources(ctx, &pb.ResourcesReq{})
		ctlPrint(resp, err)

	case "config":
		ctlConfig(rest)

	case "logs":
		if len(rest) != 0 {
			ctlFatal(2, "usage: koto ctl logs")
		}
		stream, err := ctlClient().SubscribeLogs(context.Background(), &pb.LogsReq{})
		if err != nil {
			ctlFatal(1, "logs: %v", err)
		}
		ctlStreamJSON(func() (proto.Message, error) { return stream.Recv() })

	case "watch":
		if len(rest) != 0 {
			ctlFatal(2, "usage: koto ctl watch")
		}
		stream, err := ctlClient().WatchState(context.Background(), &pb.WatchReq{})
		if err != nil {
			ctlFatal(1, "watch: %v", err)
		}
		ctlStreamJSON(func() (proto.Message, error) { return stream.Recv() })

	case "sched":
		ctlSched(rest)

	case "goal":
		ctlGoal(rest)

	case "runscript":
		// Bytes, not an event feed — no protojson framing like tail/logs. The
		// daemon SANITIZES them unless -raw (audit M9a): the guest authors this
		// output and it lands on your tty; -raw is for binary output you are
		// redirecting to a file.
		raw := false
		if len(rest) > 0 && rest[0] == "-raw" {
			raw, rest = true, rest[1:]
		}
		if len(rest) < 2 {
			ctlFatal(2, "usage: koto ctl runscript [-raw] <group> <script...>")
		}
		// REFUSED, not warned (audit 2026-09-11 L40). -raw is documented for
		// binary output being redirected to a file; allowing it onto a terminal
		// defeats the boundary it is documented against. The guest authors
		// these bytes, so with -raw on a tty it can set the title, rewrite the
		// screen, put data on the clipboard through OSC 52, or trigger whatever
		// the emulator does with a sequence nobody tested — and a warning on
		// stderr is printed BEFORE the output that does it, which is no
		// protection at all. Redirecting is the whole use case, so requiring it
		// costs the legitimate caller a `>`.
		if raw && stdoutIsTTY() {
			ctlFatal(2, "-raw writes the guest's bytes to your terminal unfiltered; redirect stdout to a file "+
				"(koto ctl runscript -raw %s ... > out.bin) or drop -raw to get the sanitized stream", rest[0])
		}
		cl := ctlClient()
		stream, err := cl.RunScript(context.Background(),
			&pb.RunScriptReq{Group: rest[0], Script: ctlMsgArg(rest[1:]), Raw: raw})
		if err != nil {
			ctlFatal(1, "runscript: %v", err)
		}
		for {
			ev, err := stream.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				ctlFatal(1, "stream: %v", err)
			}
			switch ev.Event {
			case "data":
				_, _ = os.Stdout.Write(ev.Chunk)
			case "end":
				return
			case "error":
				ctlFatal(1, "%s", ev.Error)
			}
		}

	case "shell":
		if len(rest) < 1 || len(rest) > 2 {
			ctlFatal(2, "usage: koto ctl shell <group> [session]")
		}
		session := ""
		if len(rest) == 2 {
			session = rest[1]
		}
		ctlShell(rest[0], session)

	case "acl":
		ctlAcl(rest)

	case "budget":
		budgetCliMain(rest)

	case "mcp":
		mcpCliMain(rest)

	default:
		fmt.Fprint(os.Stderr, ctlUsage)
		ctlFatal(2, "unknown verb: %s", verb)
	}
}

// ctlAcl drives the admin-only ACL management verbs. `set` builds the grants
// object from shell-friendly "verb:group,group" / "verb" (= "verb:*") tokens
// so a role can be defined without hand-writing JSON:
//
//	acl get
//	acl set ops stop:ghost restart:ghost list metrics:*
//	acl del ops
//
// A non-admin token gets PermissionDenied from the daemon (exit 1) — the
// acl_* verbs are hardcoded admin-only server-side.
func ctlAcl(args []string) {
	if len(args) < 1 {
		ctlFatal(2, "usage: koto ctl acl get|set|del ...")
	}
	sub, rest := args[0], args[1:]
	cl := ctlClient()
	ctx, cancel := ctlCtx()
	defer cancel()

	switch sub {
	case "get":
		if len(rest) != 0 {
			ctlFatal(2, "usage: koto ctl acl get")
		}
		resp, err := cl.AclGet(ctx, &pb.AclGetReq{})
		ctlPrint(resp, err)

	case "set":
		if len(rest) < 1 {
			ctlFatal(2, "usage: koto ctl acl set <role> <verb>[:<groups>] ...")
		}
		role, grantArgs := rest[0], rest[1:]
		grants := map[string]any{}
		for _, tok := range grantArgs {
			verb, targets, _ := strings.Cut(tok, ":")
			if verb == "" {
				ctlFatal(2, "acl set: empty verb in %q", tok)
			}
			if targets == "" || targets == "*" {
				grants[verb] = "*"
				continue
			}
			var list []any
			for _, g := range strings.Split(targets, ",") {
				if g = strings.TrimSpace(g); g != "" {
					list = append(list, g)
				}
			}
			grants[verb] = list
		}
		gs, err := structpb.NewStruct(grants)
		if err != nil {
			ctlFatal(2, "acl set: bad grants: %v", err)
		}
		resp, err := cl.AclSetRole(ctx, &pb.AclSetRoleReq{Role: role, Grants: gs})
		ctlPrint(resp, err)

	case "del":
		if len(rest) != 1 {
			ctlFatal(2, "usage: koto ctl acl del <role>")
		}
		resp, err := cl.AclDelRole(ctx, &pb.AclDelRoleReq{Role: rest[0]})
		ctlPrint(resp, err)

	default:
		ctlFatal(2, "unknown acl subcommand: %s (get|set|del)", sub)
	}
}

// ctlStreamJSON drains a server stream to stdout, one protojson line per
// frame, until the stream ends or errors. Shared by tail/logs/watch — every
// streaming verb prints the same one-frame-per-line shape agents can pipe
// into jq. A clean EOF (io.EOF) exits 0; any other error exits 1.
func ctlStreamJSON(recv func() (proto.Message, error)) {
	for {
		msg, err := recv()
		if err == io.EOF {
			return
		}
		if err != nil {
			ctlFatal(1, "stream: %v", err)
		}
		b, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
		fmt.Println(string(b))
	}
}

// ctlShell drives the AttachShell bidi RPC as an interactive terminal — the
// fastest way to exercise the shared-shell feature without the TUI. Puts
// stdin into raw mode (cfmakeraw-equivalent via direct termios ioctls —
// golang.org/x/sys/unix is already this module's dependency, no need for a
// separate terminal library) so keystrokes reach the guest pty unmodified,
// including control characters (ctrl-C etc. go to the remote shell, not to
// this process — ISIG is disabled). ctrl-] (0x1d) is the local detach key,
// mirroring telnet's escape convention, since raw mode swallows the usual
// ctrl-C/ctrl-D interrupt path.
func ctlShell(group, session string) {
	// EVERYTHING that can fail fatally happens BEFORE raw mode (audit
	// 2026-09-11 L166). ctlClient() calls ctlFatal on a missing credential or
	// a TLS setup error, and ctlFatal is os.Exit — which skips the deferred
	// restore and leaves the operator's terminal raw: no echo, no line
	// discipline, Enter arriving as a bare \r, recoverable only with a blind
	// `reset`. The restore-before-fatal wrapper below covers the failures that
	// can only be discovered after attaching; this covers the ones that can be
	// discovered before.
	cl := ctlClient()
	cols, rows := ctlWinsize()

	fd := int(os.Stdin.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		ctlFatal(1, "shell: stdin is not a terminal: %v", err)
	}
	raw := *old
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		ctlFatal(1, "shell: enter raw mode: %v", err)
	}
	restored := false
	restore := func() {
		if !restored {
			restored = true
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, old)
		}
	}
	defer restore()
	// ctlFatal calls os.Exit directly, which skips defers — every fatal path
	// below must restore the terminal itself first.
	fail := func(format string, a ...any) {
		restore()
		ctlFatal(1, format, a...)
	}

	// ...and a SIGNAL while raw must restore too. Only SIGWINCH was handled,
	// so a SIGTERM or SIGHUP — a closed terminal emulator, a logout, a
	// supervisor stopping the session — took the default disposition and left
	// the terminal exactly as raw as a fatal error would have (audit L166).
	// SIGINT is not in the list on purpose: raw mode clears ISIG, so ctrl-C is
	// a byte for the guest, which is the point of attaching.
	death := make(chan os.Signal, 1)
	signal.Notify(death, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-death
		restore()
		os.Exit(1)
	}()

	stream, err := cl.AttachShell(context.Background())
	if err != nil {
		fail("shell: %v", err)
	}
	if err := stream.Send(&pb.ShellInput{
		Group: group,
		Input: &pb.ShellInput_Open{Open: &pb.ShellOpen{Session: session, Cols: uint32(cols), Rows: uint32(rows)}},
	}); err != nil {
		fail("shell: open: %v", err)
	}
	fmt.Fprintf(os.Stderr, "[attached to %s — ctrl-] detaches]\r\n", group)

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			c, r := ctlWinsize()
			_ = stream.Send(&pb.ShellInput{
				Group: group,
				Input: &pb.ShellInput_Resize{Resize: &pb.ShellResize{Cols: uint32(c), Rows: uint32(r)}},
			})
		}
	}()

	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				if bytes.IndexByte(buf[:n], 0x1d) >= 0 {
					restore()
					fmt.Fprintf(os.Stderr, "\r\n[detached — session left running]\r\n")
					os.Exit(0)
				}
				chunk := append([]byte(nil), buf[:n]...)
				if serr := stream.Send(&pb.ShellInput{Group: group, Input: &pb.ShellInput_Data{Data: chunk}}); serr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var shf shellFilter
	for {
		frame, rerr := stream.Recv()
		if rerr == io.EOF {
			return
		}
		if rerr != nil {
			fail("shell: %v", rerr)
		}
		switch frame.Event {
		case "data":
			// Filtered, not relayed raw. The TUI renders these bytes through a
			// terminal emulator; this path writes them to the operator's REAL
			// terminal in raw mode, so a process in the guest could set the
			// clipboard, retitle the window, or provoke a query reply that
			// injects bytes into the pty (audit M86). shellfilter.go drops
			// exactly those classes and passes everything an editor needs.
			_, _ = os.Stdout.Write(shf.filter(frame.Chunk))
		case "end":
			restore()
			fmt.Fprintf(os.Stderr, "\r\n[connection ended — session may still be running]\r\n")
			return
		case "error":
			fail("%s", frame.Error)
		}
	}
}

func ctlWinsize() (cols, rows int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdin.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 80, 24
	}
	return int(ws.Col), int(ws.Row)
}

// ctlConfig reads or sets a group's config.json. With no -flags it's a pure
// read (the daemon returns the effective config, all keys filled). A flag is
// only sent when explicitly passed (fs.Visit), so an absent flag leaves its
// key unchanged while an explicit empty value ("") clears it — matching the
// optional-field semantics the TUI uses. Most keys apply on the next
// /restart (network/size/root/ports); model/provider/effort take effect on
// the next message; autostart is read only at daemon start.
func ctlConfig(args []string) {
	// Group is the first positional, flags follow (config <group> [-flags]).
	// Go's flag package stops at the first non-flag token, so the group must
	// lead — parse everything after it as flags.
	if len(args) < 1 {
		ctlFatal(2, "usage: koto ctl config <group> [-model M] [-network none|wan|lan|full] ...")
	}
	group, rest := args[0], args[1:]
	fs := flag.NewFlagSet("config", flag.ExitOnError)
	model := fs.String("model", "", `model (""=clear)`)
	effort := fs.String("effort", "", "reasoning effort")
	ports := fs.String("ports", "", "published ports (comma list)")
	provider := fs.String("provider", "", strings.Join(knownProviders, "|"))
	network := fs.String("network", "", "none|wan|lan|full")
	size := fs.String("size", "", "small|medium|large|xlarge")
	root := fs.String("root", "", "yes|no")
	autostart := fs.String("autostart", "", "yes|no — boot this group with the daemon")
	kvm := fs.String("kvm", "", "yes|no — nested virtualization (/dev/kvm in the guest)")
	image := fs.String("image", "", "catalog image name (koto image ls) or koto-default; applies on /restart")
	allow := fs.String("allow", "", `egress allowlist, comma list (IPs, CIDR, 10.0.0.*, a-b, host, *.host); ""=clear; applies live`)
	mode := fs.String("mode", "", "yolo|confirm|plan, of one session (-session); applies to a running turn too")
	session := fs.String("session", "", "with -mode: the chat session (\"\" = default)")
	fs.Parse(rest)
	if fs.NArg() != 0 {
		ctlFatal(2, "config: unexpected args after group: %v (flags follow the group)", fs.Args())
	}
	req := &pb.ConfigReq{Group: group}

	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["model"] {
		req.Model = model
	}
	if seen["effort"] {
		req.Effort = effort
	}
	if seen["ports"] {
		req.Ports = ports
	}
	if seen["provider"] {
		req.Provider = provider
	}
	if seen["network"] {
		req.Network = network
	}
	if seen["size"] {
		req.Size = size
	}
	if seen["root"] {
		req.Root = root
	}
	if seen["autostart"] {
		req.Autostart = autostart
	}
	if seen["kvm"] {
		req.Kvm = kvm
	}
	if seen["image"] {
		req.Image = image
	}
	if seen["allow"] {
		req.Allow = allow
	}
	// The daemon reads the session only together with a mode. Without one the
	// other flags would go to the whole group, which is not what -session says.
	switch {
	case seen["mode"]:
		req.Mode, req.Session = mode, *session
	case seen["session"]:
		ctlFatal(2, "config: -session needs -mode, every other key is the whole group's")
	}

	cl := ctlClient()
	ctx, cancel := ctlCtx()
	defer cancel()
	resp, err := cl.Config(ctx, req)
	ctlPrint(resp, err)
}

// ctlAsk is the synchronous primitive agents actually want: send a message,
// stream the reply, exit when the turn ends. It subscribes BEFORE sending so
// no frame can slip between send and subscribe, then starts capturing at the
// prompt event echoing our message (sends are queued — frames from an
// earlier in-flight turn may arrive first) and exits 0 at the next turn_end.
func ctlAsk(args []string) {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	timeout := fs.Duration("timeout", 30*time.Minute, "give up after this long")
	asJSON := fs.Bool("json", false, "print captured events as JSON lines instead of plain text")
	session := fs.String("session", "", "chat session within the group (\"\" = default)")
	fs.Parse(args)
	if fs.NArg() < 2 {
		ctlFatal(2, "usage: koto ctl ask [-timeout D] [-json] [-session S] <group> <msg...>")
	}
	group, msg := fs.Arg(0), ctlMsgArg(fs.Args()[1:])

	cl := ctlClient()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	stream, err := cl.SubscribeGroup(ctx, &pb.SubscribeReq{Group: group, SinceSeq: 0})
	if err != nil {
		ctlFatal(1, "subscribe: %v", err)
	}
	// SubscribeGroup returns once the request is WRITTEN, not once the daemon
	// has registered the subscriber. Wait for the headers the handler sends
	// after registering, or the prompt frame of our own Send can slip past.
	if _, err := stream.Header(); err != nil {
		ctlFatal(1, "subscribe: %v", err)
	}
	sendCtx, sendCancel := ctlCtx()
	resp, err := cl.Send(sendCtx, &pb.SendReq{Group: group, Msg: msg, Session: *session})
	sendCancel()
	if err != nil {
		ctlFatal(1, "send: %v", err)
	}
	if !resp.GetOk() {
		ctlFatal(1, "daemon: %s", resp.GetError())
	}

	// SubscribeGroup carries the whole GROUP, every session of it, so a
	// capture keyed on the message text alone could lock onto another
	// conversation's turn — a client with send access could pre-stage or race
	// an identical prompt in a different session and hand this command the
	// wrong output while the intended turn ran on unconsumed (audit M97).
	//
	// The session is the discriminator the events already carry, so both the
	// start and the end are qualified by it. Within ONE session the daemon
	// serializes turns, so the next `prompt` matching this text in this
	// session is this turn — two identical prompts queued back to back in the
	// same conversation are indistinguishable on the wire, which would need a
	// server-issued turn id to separate and is noted in the ledger rather than
	// pretended away.
	want := normalizeAskSession(*session)
	capturing := false
	for {
		ev, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				ctlFatal(1, "timed out after %s waiting for turn end", *timeout)
			}
			ctlFatal(1, "stream: %v", err)
		}
		if normalizeAskSession(ev.GetSession()) != want {
			continue // another conversation in this group
		}
		if !capturing {
			if ev.GetEvent() == "prompt" && ev.GetMsg() == msg {
				capturing = true
			}
			continue
		}
		if *asJSON {
			b, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(ev)
			fmt.Println(string(b))
		}
		switch ev.GetEvent() {
		case "done":
			if !*asJSON {
				fmt.Println(ev.GetText())
			}
		case "err":
			if !*asJSON {
				fmt.Fprintln(os.Stderr, ev.GetText())
			}
		case "turn_end":
			return
		}
	}
}

// normalizeAskSession folds the default session's spellings together: the
// flag accepts "" / "-" / "default", and the daemon stamps events with "".
func normalizeAskSession(s string) string {
	switch s {
	case "-", "default":
		return ""
	}
	return s
}

// ctlSched parses the shell-friendly schedule forms:
//
//	sched list [group]
//	sched add <group> <cron...> <msg...>   cron = 5 fields, or one @alias
//	sched del|on|off|run <id>
func ctlSched(args []string) {
	if len(args) < 1 {
		ctlFatal(2, "usage: koto ctl sched list|add|del|on|off|run ...")
	}
	sub, rest := args[0], args[1:]
	cl := ctlClient()
	ctx, cancel := ctlCtx()
	defer cancel()

	switch sub {
	case "list":
		g := ""
		if len(rest) == 1 {
			g = rest[0]
		} else if len(rest) > 1 {
			ctlFatal(2, "usage: koto ctl sched list [group]")
		}
		resp, err := cl.SchedList(ctx, &pb.SchedListReq{Group: g})
		ctlPrint(resp, err)

	case "add":
		if len(rest) < 3 {
			ctlFatal(2, "usage: koto ctl sched add <group> <cron...> <msg...>")
		}
		group := rest[0]
		var cron, msg string
		if strings.HasPrefix(rest[1], "@") {
			cron, msg = rest[1], strings.Join(rest[2:], " ")
		} else {
			if len(rest) < 7 {
				ctlFatal(2, "sched add: need 5 cron fields (or one @alias) + msg")
			}
			cron, msg = strings.Join(rest[1:6], " "), strings.Join(rest[6:], " ")
		}
		if msg == "" {
			ctlFatal(2, "sched add: empty message")
		}
		resp, err := cl.SchedAdd(ctx, &pb.SchedAddReq{Group: group, Cron: cron, Msg: msg})
		ctlPrint(resp, err)

	case "del", "run", "on", "off":
		if len(rest) != 1 {
			ctlFatal(2, "usage: koto ctl sched %s <id>", sub)
		}
		switch sub {
		case "del":
			resp, err := cl.SchedDel(ctx, &pb.SchedIDReq{Id: rest[0]})
			ctlPrint(resp, err)
		case "run":
			resp, err := cl.SchedRun(ctx, &pb.SchedIDReq{Id: rest[0]})
			ctlPrint(resp, err)
		default:
			resp, err := cl.SchedToggle(ctx, &pb.SchedToggleReq{Id: rest[0], Enabled: sub == "on"})
			ctlPrint(resp, err)
		}

	default:
		ctlFatal(2, "unknown sched subcommand: %s", sub)
	}
}

func ctlGoal(args []string) {
	if len(args) < 1 {
		ctlFatal(2, "usage: koto ctl goal set|list|approve|pause|interrupt|resume|cancel|steer ...")
	}
	sub, rest := args[0], args[1:]
	cl := ctlClient()
	ctx, cancel := ctlCtx()
	defer cancel()

	switch sub {
	case "set":
		fs := flag.NewFlagSet("goal set", flag.ExitOnError)
		max := fs.Int("max", 0, "max iterations (0 = default)")
		plan := fs.String("plan", "yes", "plan-first (yes|no)")
		name := fs.String("name", "", "short run name (also its session name); default: slugged from the goal")
		session := fs.String("session", "", "origin session the goal is set from (handoff + tree nesting); default: the group's default session")
		mode := fs.String("mode", "", "goal session mode: yolo (default) | confirm — every tool call waits for the operator; a confirm/plan origin session forces confirm")
		fs.Parse(rest)
		const usage = "usage: koto ctl goal set [-max N] [-plan=no] [-mode yolo|confirm] [-name x] [-session s] <group> <goal> :: <criteria>"
		words := fs.Args()
		if len(words) < 2 {
			ctlFatal(2, usage)
		}
		group, words := words[0], words[1:]
		sep := -1
		for i, w := range words {
			if w == "::" {
				sep = i
				break
			}
		}
		if sep <= 0 || sep == len(words)-1 {
			ctlFatal(2, usage)
		}
		req := &pb.GoalSetReq{
			Group:         group,
			Name:          *name,
			Session:       *session,
			Text:          strings.Join(words[:sep], " "),
			Criteria:      strings.Join(words[sep+1:], " "),
			MaxIterations: int32(*max),
			Mode:          *mode,
		}
		switch *plan {
		case "yes":
		case "no":
			req.Plan = proto.Bool(false)
		default:
			ctlFatal(2, "goal set: -plan takes yes or no")
		}
		resp, err := cl.GoalSet(ctx, req)
		ctlPrint(resp, err)

	case "list":
		g := ""
		if len(rest) == 1 {
			g = rest[0]
		} else if len(rest) > 1 {
			ctlFatal(2, "usage: koto ctl goal list [group]")
		}
		resp, err := cl.GoalList(ctx, &pb.GoalListReq{Group: g})
		ctlPrint(resp, err)

	case "approve", "pause", "interrupt", "resume", "cancel":
		// The optional name picks one of the group's CONCURRENT goals; with
		// exactly one candidate it may be omitted.
		if len(rest) != 1 && len(rest) != 2 {
			ctlFatal(2, "usage: koto ctl goal %s <group> [name]", sub)
		}
		req := &pb.GoalGroupReq{Group: rest[0]}
		if len(rest) == 2 {
			req.Name = rest[1]
		}
		var resp proto.Message
		var err error
		switch sub {
		case "approve":
			resp, err = cl.GoalApprove(ctx, req)
		case "pause":
			resp, err = cl.GoalPause(ctx, req)
		case "interrupt":
			resp, err = cl.GoalInterrupt(ctx, req)
		case "resume":
			resp, err = cl.GoalResume(ctx, req)
		case "cancel":
			resp, err = cl.GoalCancel(ctx, req)
		}
		ctlPrint(resp, err)

	case "steer", "redirect":
		// koto ctl goal steer <group> [name=<run>] <text...> — durable
		// operator steer (GoalSteer, operator-only). redirect: same record,
		// and the running turn is aborted for a fresh iteration now.
		usage := "usage: koto ctl goal " + sub + " <group> [name=<run>] <text...>"
		if len(rest) < 2 {
			ctlFatal(2, "%s", usage)
		}
		req := &pb.GoalSteerReq{Group: rest[0], Redirect: sub == "redirect"}
		words := rest[1:]
		if strings.HasPrefix(words[0], "name=") {
			req.Name, words = strings.TrimPrefix(words[0], "name="), words[1:]
		}
		req.Text = strings.Join(words, " ")
		if strings.TrimSpace(req.Text) == "" {
			ctlFatal(2, "%s", usage)
		}
		resp, err := cl.GoalSteer(ctx, req)
		ctlPrint(resp, err)

	case "amend":
		// koto ctl goal amend <group> [name=<run>] [text=<..>] [criteria=<..>] [max=<n>]
		// — versioned spec edit (GoalAmend, operator-only). Each key=value
		// takes the rest of its word; quote values with spaces.
		usage := "usage: koto ctl goal amend <group> [name=<run>] [text=<goal>] [criteria=<criteria>] [max=<n>]"
		if len(rest) < 2 {
			ctlFatal(2, "%s", usage)
		}
		req := &pb.GoalAmendReq{Group: rest[0]}
		for _, w := range rest[1:] {
			k, v, ok := strings.Cut(w, "=")
			if !ok {
				ctlFatal(2, "%s", usage)
			}
			switch k {
			case "name":
				req.Name = v
			case "text":
				req.Text = &v
			case "criteria":
				req.Criteria = &v
			case "max", "max_iterations":
				n, err := strconv.ParseInt(v, 10, 32)
				if err != nil {
					ctlFatal(2, "max must be a number: %q", v)
				}
				n32 := int32(n)
				req.MaxIterations = &n32
			default:
				ctlFatal(2, "%s", usage)
			}
		}
		if req.Text == nil && req.Criteria == nil && req.MaxIterations == nil {
			ctlFatal(2, "%s", usage)
		}
		resp, err := cl.GoalAmend(ctx, req)
		ctlPrint(resp, err)

	default:
		ctlFatal(2, "unknown goal subcommand: %s", sub)
	}
}

// stdoutIsTTY reports whether stdout is a terminal — the case where raw
// guest bytes are dangerous rather than merely unformatted.
func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// ctlGroupAndFlags parses `<group> [-flags]` or `[-flags] <group>`: Go's flag
// package stops at the first positional, so a leading group is split off
// before parsing (koto spawn <g> --image <name>).
func ctlGroupAndFlags(fs *flag.FlagSet, args []string) (string, error) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if err := fs.Parse(args[1:]); err != nil {
			return "", err
		}
		if fs.NArg() != 0 {
			return "", fmt.Errorf("unexpected args: %v", fs.Args())
		}
		return args[0], nil
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 1 {
		return "", fmt.Errorf("want exactly one group, got %v", fs.Args())
	}
	return fs.Arg(0), nil
}

// ctlSpawn is `koto ctl spawn` (topLevel=false) and its `koto spawn`
// shorthand (topLevel=true); see spawnCliIdentity for the identity default.
func ctlSpawn(rest []string, topLevel bool) {
	cmd := "koto ctl spawn"
	if topLevel {
		cmd = "koto spawn"
	}
	fs := flag.NewFlagSet("spawn", flag.ExitOnError)
	provider := fs.String("provider", "", strings.Join(knownProviders, "|"))
	model := fs.String("model", "", "model override")
	image := fs.String("image", "", "catalog image name (koto image ls); pinned by digest")
	group, err := ctlGroupAndFlags(fs, rest)
	if err != nil {
		ctlFatal(2, "usage: %s <group> [-provider P] [-model M] [-image NAME]", cmd)
	}
	cl := ctlClientAs(spawnCliIdentity(topLevel, *image))
	ctx, cancel := ctlBootCtx() // spawn boots a VM: boot timeout + margin, not 30s
	defer cancel()
	resp, err := cl.Spawn(ctx, &pb.SpawnReq{Group: group, Provider: *provider, Model: *model, Image: *image})
	ctlPrint(resp, err)
}
