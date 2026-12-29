package crawler

import (
	"context"
	"time"
)

// EventOp describes the filesystem change detected by Watcher.
type EventOp int

const (
	OpCreate EventOp = iota + 1
	OpModify
	OpRemove
)

// String returns a readable event operation name.
func (op EventOp) String() string {
	switch op {
	case OpCreate:
		return "create"
	case OpModify:
		return "modify"
	case OpRemove:
		return "remove"
	default:
		return "unknown"
	}
}

// Event represents a single incremental filesystem change for an eligible file.
type Event struct {
	Op    EventOp
	Entry FileEntry
}

// DefaultWatchInterval is the default polling cadence for PollWatcher.
const DefaultWatchInterval = 2 * time.Second

// Watcher abstracts incremental change detection so native macOS FSEvents or fsnotify
// can replace PollWatcher later without changing internal/daemon.
type Watcher interface {
	Watch(ctx context.Context) (<-chan []Event, error)
}

type fileFingerprint struct {
	size    int64
	modTime time.Time
}

// PollWatcher detects created, modified, and removed files (including newly created
// nested directories and deleted directory subtrees) using stdlib Walk.
type PollWatcher struct {
	root     string
	opts     Options
	interval time.Duration
	snapshot map[string]fileFingerprint
}

// NewPollWatcher creates a PollWatcher rooted at root using opts and polling every interval.
// SeedSnapshot may be called via ScanOnce to initialize baseline state before Watch.
func NewPollWatcher(root string, opts Options, interval time.Duration) *PollWatcher {
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	return &PollWatcher{
		root:     root,
		opts:     normalizeOptions(opts),
		interval: interval,
		snapshot: make(map[string]fileFingerprint),
	}
}

// ScanOnce walks root and returns all create/modify/remove events since the previous scan.
// On a fatal crawl error (e.g., cancelled context), existing snapshot state is preserved.
func (w *PollWatcher) ScanOnce(ctx context.Context) ([]Event, Stats, error) {
	entries, stats, err := Crawl(ctx, w.root, w.opts)
	if err != nil {
		return nil, stats, err
	}

	next := make(map[string]fileFingerprint, len(entries))
	var events []Event

	for _, entry := range entries {
		fp := fileFingerprint{size: entry.Size, modTime: entry.ModTime}
		next[entry.Path] = fp

		prev, exists := w.snapshot[entry.Path]
		if !exists {
			events = append(events, Event{Op: OpCreate, Entry: entry})
			continue
		}
		if prev.size != fp.size || !prev.modTime.Equal(fp.modTime) {
			events = append(events, Event{Op: OpModify, Entry: entry})
		}
	}

	for path := range w.snapshot {
		if _, exists := next[path]; !exists {
			events = append(events, Event{
				Op:    OpRemove,
				Entry: FileEntry{Path: path},
			})
		}
	}

	w.snapshot = next
	return events, stats, nil
}

// Watch polls root on w.interval until ctx is canceled, sending non-empty event batches
// on the returned channel and closing it cleanly on exit.
func (w *PollWatcher) Watch(ctx context.Context) (<-chan []Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ch := make(chan []Event, 8)
	go func() {
		defer close(ch)
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				events, _, err := w.ScanOnce(ctx)
				if err != nil || len(events) == 0 {
					continue
				}
				select {
				case ch <- events:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return ch, nil
}
