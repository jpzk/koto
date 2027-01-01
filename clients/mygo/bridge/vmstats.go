package main

// vmstats.go: the sizes, the setup and the host's numbers of the stats and
// fleet frames. They are of the List and Resources answers that stats.go has
// anyway; clients/mygo/backend/vmstats.go is the other end.

import (
	"strings"

	"koto-protocol/pb"
)

// vmOut are the sizes behind a group VM's percentages, in bytes, and what the
// VM costs the host. 0 means unknown.
type vmOut struct {
	VCPUs     int   `json:"vcpus,omitempty"`
	MemUsed   int64 `json:"mem_used,omitempty"`
	MemTotal  int64 `json:"mem_total,omitempty"`
	DiskUsed  int64 `json:"disk_used,omitempty"` // /workspace
	DiskTotal int64 `json:"disk_total,omitempty"`
	// The root filesystem, which installed packages fill. Root is its fill
	// as df has it, 0..1, and means something only with a RootTotal.
	Root      float64 `json:"root,omitempty"`
	RootUsed  int64   `json:"root_used,omitempty"`
	RootTotal int64   `json:"root_total,omitempty"`
	// Growth of the disk image on the host per hour, measured over
	// GrowthSpan seconds; without a span it is unknown.
	Growth     int64 `json:"growth,omitempty"`
	GrowthSpan int64 `json:"growth_span,omitempty"`
	Alloc      int64 `json:"alloc,omitempty"` // host disk the workspace takes
	RSS        int64 `json:"rss,omitempty"`   // the VM process's memory, its peak
}

// infoOut are a group's state and setup. A Network of "" is a daemon that
// does not say, and then Allow and Sudo mean nothing either.
type infoOut struct {
	Running  bool   `json:"running,omitempty"`
	Stalled  bool   `json:"stalled,omitempty"`
	Provider string `json:"provider,omitempty"`
	Network  string `json:"network,omitempty"`
	Allow    int    `json:"allow,omitempty"`     // entries of the allowlist
	AllowBad bool   `json:"allow_bad,omitempty"` // it cannot be read: all is denied
	Sudo     bool   `json:"sudo,omitempty"`
}

// hostOut are the host's disk and memory, in bytes, and its groups. Without
// a DiskTotal the disk is unknown, without Groups everything else is; a MemCap
// of 0 is no cap.
type hostOut struct {
	DiskFree     int64 `json:"disk_free,omitempty"`
	DiskTotal    int64 `json:"disk_total,omitempty"`
	MemCommitted int64 `json:"mem_committed,omitempty"` // promised to the running VMs
	MemCap       int64 `json:"mem_cap,omitempty"`
	Groups       int   `json:"groups,omitempty"`
	Running      int   `json:"running,omitempty"`
}

// vmSizes is g for the client. What does not add up is left unknown.
func vmSizes(g *pb.GroupResources) *vmOut {
	out := &vmOut{VCPUs: int(max(0, g.GetVcpus())), Alloc: max(0, g.GetAllocBytes()), RSS: max(0, g.GetRssBytes())}
	if t, a := g.GetGuestMemTotalBytes(), g.GetGuestMemAvailBytes(); t > 0 && a >= 0 && a <= t {
		out.MemUsed, out.MemTotal = t-a, t
	}
	if t, u := g.GetGuestDiskTotalBytes(), g.GetGuestDiskUsedBytes(); t > 0 && u >= 0 && u <= t {
		out.DiskUsed, out.DiskTotal = u, t
	}
	if t, a, u := g.GetGuestRootTotalBytes(), g.GetGuestRootAvailBytes(), g.GetGuestRootUsedBytes(); t > 0 && a >= 0 && u >= 0 && a <= t && u <= t-a && u+a > 0 {
		out.Root, out.RootUsed, out.RootTotal = float64(u)/float64(u+a), u, t
	}
	if s := g.GetGrowthSpanSeconds(); s > 0 {
		out.Growth, out.GrowthSpan = g.GetGrowthBytesPerHour(), s
	}
	return out
}

func groupInfo(gi *pb.GroupInfo) *infoOut {
	if gi == nil {
		return nil
	}
	out := &infoOut{Running: gi.GetRunning(), Stalled: gi.GetStalled(), Provider: gi.GetProvider(),
		Network: gi.GetNetwork(), Allow: len(gi.GetAllow()), Sudo: gi.GetRoot()}
	// The daemon's word for a stored list that it cannot read.
	if out.Allow == 1 && strings.HasPrefix(gi.GetAllow()[0], "!") {
		out.Allow, out.AllowBad = 0, true
	}
	return out
}

func hostStats(h *pb.HostResources) *hostOut {
	if h == nil {
		return nil
	}
	const mib = 1 << 20
	out := &hostOut{MemCommitted: int64(max(0, h.GetMemCommittedMib())) * mib, MemCap: int64(max(0, h.GetMemCapMib())) * mib,
		Groups: int(h.GetGroups()), Running: int(h.GetRunningGroups())}
	if t, f := h.GetFsTotalBytes(), h.GetFsFreeBytes(); t > 0 && f >= 0 && f <= t {
		out.DiskFree, out.DiskTotal = f, t
	}
	return out
}
