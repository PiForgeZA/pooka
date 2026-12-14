package backend

import "time"

// File watch (SPEC 19.4).

// WatchOptions names what to watch. Paths are absolute inside the environment.
type WatchOptions struct {
	Paths     []string
	Recursive bool
}

// FileEvent is one change under a watched path. Event is create, modify,
// delete, rename or attrib.
type FileEvent struct {
	Event string
	Path  string
	Time  time.Time
	IsDir bool
}
