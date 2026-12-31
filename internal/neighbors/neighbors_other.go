//go:build !linux

package neighbors

// New returns nil: reading the neighbor table is only supported on Linux.
// Devices are then identified by IP address alone.
func New() *Table { return nil }

// Entries is never called on a nil Table; it exists so the package compiles everywhere.
func (t *Table) Entries() (map[string]string, error) { return nil, nil }

// DefaultGateway is not detected off Linux.
func DefaultGateway() string { return "" }
