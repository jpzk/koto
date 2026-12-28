package main

// ctl_endpoint.go: the per-session ctl endpoint.
//
// Besides the shared /workspace/.cs/ctl FIFO, fcguest keeps one FIFO per chat
// session, /workspace/.cs/ctl.d/<session> ("default" for the default
// session), and exports its path to every turn as KOTO_CTL. A line written
// there reaches the daemon with CtlRequest.endpoint_session set by fcguest.
// That field sits outside the cmd oneof, so no JSON line can set it.
//
// For the verbs that name the CALLER's own session (ctlCallerSessionField)
// the endpoint is authoritative:
//   - field omitted: filled in from the endpoint. A goal_set written by a
//     prompt that never heard of "session" still nests under, and hands off
//     to, the session that wrote it.
//   - field equal to the endpoint session ("" / "-" / "default" all mean
//     the default session): accepted unchanged.
//   - field naming ANOTHER session: REFUSED with an error, never silently
//     rewritten. A disagreement means the writer is confused about where it
//     runs (a copied example, a stale variable), and acting on either value
//     would hide that.
//
// The legacy shared ctl (endpoint_session empty) is unchanged: the JSON field
// if present, else the #210 inference (goal_set: the sole busy named chat
// session, else default).
//
// This is about making the origin independent of the prompt, not a security
// boundary: every session of a group runs as the same guest uid and can write
// any FIFO in ctl.d. Permission modes are still enforced by callerSessionModes,
// which counts every busy session regardless of what the request names.

import (
	"fmt"
	"strings"

	"koto-protocol/pb"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// ctlCallerSessionField maps a verb to the field of its request message that
// names the caller's own session. Target-session fields (send.session,
// steer.session, compact.session) are deliberately absent: they name where
// the request goes, not who sent it. TestCtlEndpointFieldsExist pins that
// every entry resolves to a string field of the verb's message.
var ctlCallerSessionField = map[string]string{
	"goal_set":   "session",
	"job_done":   "session",
	"notify":     "session",
	"send":       "from_session",
	"steer":      "from_session",
	"goal_steer": "from_session",
	"ask":        "session",
}

// ctlBindEndpoint applies the endpoint rule above to req in place. nil error
// for a legacy request, a verb without a caller field, or a consistent one.
func ctlBindEndpoint(req *pb.CtlRequest) error {
	ep := req.GetEndpointSession()
	if ep == "" {
		return nil
	}
	epN, err := normalizeSession(ep)
	if err != nil {
		return fmt.Errorf("ctl: endpoint session: %v", err)
	}
	ref := req.ProtoReflect()
	fd := ref.WhichOneof(ref.Descriptor().Oneofs().ByName("cmd"))
	if fd == nil {
		return nil
	}
	fname, ok := ctlCallerSessionField[string(fd.Name())]
	if !ok {
		return nil
	}
	msg := ref.Mutable(fd).Message()
	f := msg.Descriptor().Fields().ByName(protoreflect.Name(fname))
	if f == nil || f.Kind() != protoreflect.StringKind {
		return fmt.Errorf("ctl: internal: %s has no string field %s", fd.Name(), fname)
	}
	if claimed := strings.TrimSpace(msg.Get(f).String()); claimed != "" {
		cN, cerr := normalizeSession(claimed)
		if cerr != nil || cN != epN {
			return fmt.Errorf("ctl: %s %q does not match this ctl endpoint (session %q); omit it, or write to the shared /workspace/.cs/ctl",
				fname, truncateBytes(claimed, 40), sessionMarkerName(epN))
		}
	}
	v := epN
	if v == "" {
		// Explicit, so goal_set skips the legacy busy-session inference.
		v = "default"
	}
	msg.Set(f, protoreflect.ValueOfString(v))
	return nil
}
