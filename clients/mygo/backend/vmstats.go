package backend

// vmstats.go is the client's end of clients/mygo/bridge/vmstats.go.

// VMStats are the sizes behind a group VM's percentages, in bytes, and what the
// VM costs the host. 0 means unknown.
type VMStats struct {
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

// GroupStats are a group's state and setup. A Network of "" is a daemon that
// does not say, and then Allow and Sudo mean nothing either.
type GroupStats struct {
	Running  bool   `json:"running,omitempty"`
	Stalled  bool   `json:"stalled,omitempty"`
	Provider string `json:"provider,omitempty"`
	Network  string `json:"network,omitempty"`
	Allow    int    `json:"allow,omitempty"`     // entries of the allowlist
	AllowBad bool   `json:"allow_bad,omitempty"` // it cannot be read: all is denied
	Sudo     bool   `json:"sudo,omitempty"`
}

// HostStats are the host's disk and memory, in bytes, and its groups. Without
// a DiskTotal the disk is unknown, without Groups everything else is; a MemCap
// of 0 is no cap.
type HostStats struct {
	DiskFree     int64 `json:"disk_free,omitempty"`
	DiskTotal    int64 `json:"disk_total,omitempty"`
	MemCommitted int64 `json:"mem_committed,omitempty"` // promised to the running VMs
	MemCap       int64 `json:"mem_cap,omitempty"`
	Groups       int   `json:"groups,omitempty"`
	Running      int   `json:"running,omitempty"`
}
