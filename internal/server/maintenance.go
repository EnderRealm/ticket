package server

import "time"

// MaintenanceStatus is the machine's Git sync and journal loops as GET
// /api/status reports them under `maintenance`. One process on a machine owns
// the loops at a time; Owner says whether it is this one, and HolderPID names
// the process holding them when that is known.
type MaintenanceStatus struct {
	Owner     bool `json:"owner"`
	HolderPID int  `json:"holder_pid,omitempty"`
	// Cycles counts the cycles this process ran as the owner.
	Cycles  int           `json:"cycles"`
	Sync    SyncStatus    `json:"sync"`
	Journal JournalStatus `json:"journal"`
}

// SyncStatus is the central store's Git sync as of its last cycle. LastError
// is that cycle's warning, empty when it was clean; LastSuccess is the last
// clean cycle, kept across failures.
type SyncStatus struct {
	LastAttempt *time.Time `json:"last_attempt,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
}

// JournalStatus is the last journal cycle: each journaling project's result,
// or Error when the config could not be read and no project ran.
type JournalStatus struct {
	LastCycle *time.Time                      `json:"last_cycle,omitempty"`
	Error     string                          `json:"error,omitempty"`
	Projects  map[string]JournalProjectStatus `json:"projects,omitempty"`
}

// JournalProjectStatus is one project's part of a journal cycle.
type JournalProjectStatus struct {
	Appended int      `json:"appended"`
	Closed   int      `json:"closed"`
	Warnings []string `json:"warnings,omitempty"`
	Error    string   `json:"error,omitempty"`
}
