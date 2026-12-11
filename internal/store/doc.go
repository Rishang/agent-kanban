// Package store is the board: projects, tasks, plans, comments and events, kept in a local SQLite file
// (store.go, db.go, plans.go). Where that state lives beyond this machine is the storage adapter's job:
// adapter.go picks one by URL scheme (Turso sync, or the object adapter in replica.go for S3 and folders),
// and state.go defines the canonical JSON that every backend shares and `agent-kanban state` migrates with.
package store
