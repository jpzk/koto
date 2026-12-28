package backend

import "context"

// GroupConfig is a group's configuration as the daemon runs it. Values has
// one string per key of the TUI's edit dialog: provider, model, effort,
// network, size, root, autostart, kvm, ports, allow; "" is the default. A
// key that is missing could not be read and must not be changed.
type GroupConfig struct {
	Values map[string]string
	// Providers have a login on the daemon's host; nil if it did not say.
	Providers []string
}

// Model is one model a provider offers.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ConfigSaved is how far a SetGroupConfig got, also when it failed: Saved
// without Restarted means the new values wait for the next start.
type ConfigSaved struct {
	Saved, Restarted bool
	Values           map[string]string // after the save
}

// ConfigBackend is a Backend that can read and change a group's
// configuration.
type ConfigBackend interface {
	GroupConfig(ctx context.Context, group string) (GroupConfig, error)
	Models(ctx context.Context, group, provider string) ([]Model, error)
	// SetGroupConfig changes the keys in set only, then restarts the
	// group's VM if restart is set.
	SetGroupConfig(ctx context.Context, group string, set map[string]string, restart bool) (ConfigSaved, error)
}
