package main

// ctlpb.go — the protobuf face of the in-guest control plane (vsock 9002,
// protocol/guest.proto → CtlRequest/CtlResponse).
//
// ctlDispatch (ctl.go) stays the typed core: its verb handlers, the
// authorization rules and every existing test speak the JSON envelope the
// plane was born with. This adapter sits between the wire and that core:
//
//   CtlRequest (decoded, so already shape-validated: closed verb set via the
//   oneof, typed fields, bytes as bytes) → the equivalent JSON envelope →
//   ctlDispatch → the verb's response struct → CtlResponse.
//
// The JSON hop is host-internal and post-validation — the daemon never
// parses guest-authored JSON on this plane any more; the guest agent turns
// the shell tools' JSON lines into a CtlRequest with strict protojson before
// they leave the guest, and anything that doesn't fit the schema is refused
// there (fcguest/ctl.go). Folding the handlers onto the pb types directly is
// a mechanical follow-up; this adapter is what the tests pin.

import (
	"context"
	"encoding/json"
	"fmt"

	"koto-protocol/pb"

	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// ctlReqEnvelope renders a decoded CtlRequest as the JSON line ctlDispatch
// consumes: the oneof's field name is the verb, its message the fields.
// protojson emits proto names (the JSON keys the shell tools already write)
// and bytes as base64 — exactly the encoding the verb handlers expect.
func ctlReqEnvelope(req *pb.CtlRequest) ([]byte, string, error) {
	ref := req.ProtoReflect()
	fd := ref.WhichOneof(ref.Descriptor().Oneofs().ByName("cmd"))
	if fd == nil {
		return nil, "", fmt.Errorf("ctl: empty request")
	}
	verb := string(fd.Name())
	inner := ref.Get(fd).Message().Interface()
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(inner)
	if err != nil {
		return nil, verb, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, verb, err
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	m["cmd"], _ = json.Marshal(verb)
	line, err := json.Marshal(m)
	return line, verb, err
}

// ctlDispatchPB serves one control-plane request from group owner.
// ctlLogMax is how much of a ctl request body reaches the daemon log.
const ctlLogMax = 512

func ctlLogLine(line []byte, verb string) string {
	if len(line) <= ctlLogMax {
		return string(line)
	}
	return fmt.Sprintf("%s (%d bytes, body elided)", verb, len(line))
}

func ctlDispatchPB(owner string, req *pb.CtlRequest) *pb.CtlResponse {
	// Per-session endpoint first (ctl_endpoint.go): fill the caller's
	// session from the endpoint, or refuse a JSON session that disagrees.
	if err := ctlBindEndpoint(req); err != nil {
		verb := ""
		if fd := req.ProtoReflect().WhichOneof(req.ProtoReflect().Descriptor().Oneofs().ByName("cmd")); fd != nil {
			verb = string(fd.Name())
		}
		audit(auditEvent{Verb: auditVerbName(verb), Group: owner, Target: owner,
			Session: auditScalar(req.GetEndpointSession()), Outcome: AuditRefused, Reason: err.Error()})
		emitLogfG("ctl", owner, "warn", "[%s] %s refused: %v", owner, verb, err)
		return &pb.CtlResponse{Error: err.Error()}
	}
	line, verb, err := ctlReqEnvelope(req)
	if err != nil {
		// Never reaches ctlDispatch, so audit it here: a malformed or
		// unknown-verb frame from a guest is itself a security signal.
		audit(auditEvent{Verb: "malformed", Group: owner, Target: owner,
			Outcome: AuditError, Reason: err.Error()})
		return &pb.CtlResponse{Error: err.Error()}
	}
	// The verb and the envelope's SIZE, not its body. Every ctl request is
	// guest-authored, and this line is mirrored to stderr, kept in the log
	// ring and fanned out to every SubscribeLogs subscriber — so logging the
	// full converted request handed a guest a megabyte-per-frame amplifier on
	// the daemon's own logging path, and it did so BEFORE any authorization
	// decision (audit M115). Small requests still log in full, which is what
	// makes the ctl log useful; the cap is where a payload starts being a
	// payload rather than a command.
	emitLogfG("ctl", owner, "info", "[%s] %s", owner, ctlLogLine(line, verb))
	_, ctlSp := otelSpan(context.Background(), "koto.ctl", owner,
		attribute.String("koto.ctl.verb", verb), attribute.String("request_id", otelNewID()))
	resp, err := ctlRespToPB(ctlDispatch(owner, line))
	if err == nil && resp.GetError() != "" {
		ctlSp.SetAttributes(attribute.String("koto.ctl.error", truncateBytes(resp.GetError(), 256)))
	}
	otelEnd(ctlSp, err)
	if err != nil {
		emitLogfG("ctl", owner, "error", "[%s] %s: %v", owner, verb, err)
		return &pb.CtlResponse{Error: "ctl: internal: " + err.Error()}
	}
	return resp
}

// ctlRespToPB maps every response type ctlDispatch can return onto
// CtlResponse. An unmapped type is an error, not a silent empty reply —
// TestCtlPBEveryVerbMaps pins that each verb's response has a case here.
func ctlRespToPB(v any) (*pb.CtlResponse, error) {
	switch r := v.(type) {
	case baseResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error}, nil
	case spawnResp:
		port, err := portToPB(r.Port)
		if err != nil {
			return nil, err
		}
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error, Result: &pb.CtlResponse_Port{Port: port}}, nil
	case listResp:
		groups := map[string]*pb.GroupInfo{}
		for g, gi := range r.Groups {
			groups[g] = toPBGroupInfo(gi)
		}
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_List{List: &pb.ListResp{Ok: r.OK, Error: r.Error, Groups: groups}}}, nil
	case resourcesResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Resources{Resources: toPBResources(r)}}, nil
	case configResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Config{Config: &pb.ConfigResp{Ok: r.OK, Error: r.Error, Config: toStruct(r.Config)}}}, nil
	case ctlMcpViewResp:
		var view *structpb.Struct
		if r.View != nil {
			view = toStruct(mcpToMap(r.View))
		}
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_McpView{McpView: &pb.CtlMcpViewResp{Mcp: view}}}, nil
	case ctlTailResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Tail{Tail: &pb.CtlTailResp{Text: r.Text}}}, nil
	case goalResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Goal{Goal: &pb.GoalResp{Ok: r.OK, Error: r.Error, Item: toPBGoalItem(r.Item)}}}, nil
	case goalListResp:
		out := &pb.GoalListResp{Ok: r.OK, Error: r.Error}
		for _, it := range r.Goals {
			out.Goals = append(out.Goals, toPBGoalItem(it))
		}
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error, Result: &pb.CtlResponse_Goals{Goals: out}}, nil
	case askResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Ask{Ask: &pb.AskResp{AskId: r.AskID, Answered: r.Answered, Answer: r.Answer, Pending: r.Pending, Nonce: r.Nonce}}}, nil
	case schedAddResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Sched{Sched: &pb.SchedAddResp{Ok: r.OK, Error: r.Error, Item: toPBScheduleItem(r.Item)}}}, nil
	case steerCtlResp:
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error,
			Result: &pb.CtlResponse_Interrupted{Interrupted: r.Interrupted}}, nil
	case schedListResp:
		out := &pb.SchedListResp{Ok: r.OK, Error: r.Error}
		for _, it := range r.Schedules {
			out.Schedules = append(out.Schedules, toPBScheduleItem(it))
		}
		return &pb.CtlResponse{Ok: r.OK, Error: r.Error, Result: &pb.CtlResponse_Scheds{Scheds: out}}, nil
	}
	return nil, fmt.Errorf("unmapped ctl response type %T", v)
}

// toPBResources converts the ctl plane's resources answer (with its
// precomputed ratios — see resourcesCtlResp) to the wire message.
func toPBResources(r resourcesResp) *pb.ResourcesResp {
	out := &pb.ResourcesResp{
		Ok: r.OK, Error: r.Error,
		Host: &pb.HostResources{
			FsTotalBytes:     r.Host.FSTotalBytes,
			FsFreeBytes:      r.Host.FSFreeBytes,
			FsUsedPct:        r.Host.FSUsedPct,
			AllocTotalBytes:  r.Host.AllocTotalBytes,
			ProvisionedBytes: r.Host.ProvisionedBytes,
			Groups:           r.Host.Groups,
			RunningGroups:    r.Host.RunningGroups,
			MemCapMib:        r.Host.MemCapMiB,
			MemCommittedMib:  r.Host.MemCommittedMiB,
			MemHostTotalMib:  r.Host.MemHostTotalMiB,
		},
	}
	for _, g := range r.Groups {
		out.Groups = append(out.Groups, &pb.GroupResources{
			Group:               g.Group,
			Running:             g.Running,
			AllocBytes:          g.AllocBytes,
			DeclaredBytes:       g.DeclaredBytes,
			AllocPct:            g.AllocPct,
			GrowthBytesPerHour:  g.GrowthBytesPerHour,
			GrowthSpanSeconds:   g.GrowthSpanSeconds,
			RssBytes:            g.RSSBytes,
			CpuPct:              g.CPUPct,
			Vcpus:               g.Vcpus,
			MemMib:              g.MemMiB,
			GuestMemTotalBytes:  g.GuestMemTotalBytes,
			GuestMemAvailBytes:  g.GuestMemAvailBytes,
			GuestMemUsedPct:     g.GuestMemUsedPct,
			GuestDiskTotalBytes: g.GuestDiskTotalBytes,
			GuestDiskAvailBytes: g.GuestDiskAvailBytes,
			GuestDiskUsedBytes:  g.GuestDiskUsedBytes,
			GuestDiskUsedPct:    g.GuestDiskUsedPct,
			GuestRootTotalBytes: g.GuestRootTotalBytes,
			GuestRootAvailBytes: g.GuestRootAvailBytes,
			GuestRootUsedBytes:  g.GuestRootUsedBytes,
			MemCommittedMib:     g.MemCommittedMiB,
		})
	}
	return out
}

// ctlRequestFromJSON is the guest agent's conversion, mirrored host-side for
// tests and for `koto ctl`-style tooling: a {"cmd":"<verb>", ...fields} line
// becomes a CtlRequest via STRICT protojson (unknown field, wrong type, or
// unknown verb → error). Kept byte-compatible with fcguest/ctl.go.
func ctlRequestFromJSON(line []byte) (*pb.CtlRequest, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return nil, err
	}
	var verb string
	if err := json.Unmarshal(m["cmd"], &verb); err != nil || verb == "" {
		return nil, fmt.Errorf("ctl: missing cmd")
	}
	delete(m, "cmd")
	inner, _ := json.Marshal(m)
	env, _ := json.Marshal(map[string]json.RawMessage{verb: inner})
	req := &pb.CtlRequest{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(env, req); err != nil {
		return nil, fmt.Errorf("ctl: %v", err)
	}
	if req.ProtoReflect().WhichOneof(req.ProtoReflect().Descriptor().Oneofs().ByName("cmd")) == nil {
		return nil, fmt.Errorf("ctl: unknown verb %q", verb)
	}
	return req, nil
}
