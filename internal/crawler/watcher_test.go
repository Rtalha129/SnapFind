package crawler

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPollWatcherCreateModifyDeleteDir(t *testing.T) {
	root := t.TempDir()
	w := NewPollWatcher(root, DefaultOptions(), 20*time.Millisecond)
	ctx := context.Background()

	// Initial empty scan.
	events, _, err := w.ScanOnce(ctx)
	if err != nil || len(events) != 0 {
		t.Fatalf("expected 0 initial events, got %d err=%v", len(events), err)
	}

	// Create files inside a nested directory.
	subDir := filepath.Join(root, "nested")
	aPath := filepath.Join(subDir, "a.md")
	bPath := filepath.Join(subDir, "b.txt")
	mustWriteFile(t, aPath, []byte("initial a"))
	mustWriteFile(t, bPath, []byte("initial b"))

	events, _, err = w.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce create failed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 create events, got %+v", events)
	}
	for _, ev := range events {
		if ev.Op != OpCreate {
			t.Errorf("expected OpCreate, got %s", ev.Op)
		}
	}

	// Unchanged rescan emits nothing.
	events, _, err = w.ScanOnce(ctx)
	if err != nil || len(events) != 0 {
		t.Fatalf("expected 0 unchanged events, got %+v err=%v", events, err)
	}

	// Modify a.md with distinct size and mtime.
	mustWriteFile(t, aPath, []byte("modified content longer than before"))
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(aPath, future, future)

	events, _, err = w.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce modify failed: %v", err)
	}
	if len(events) != 1 || events[0].Op != OpModify || events[0].Entry.Path != aPath {
		t.Fatalf("expected single OpModify for %s, got %+v", aPath, events)
	}

	// Delete the entire nested directory — both files must emit OpRemove.
	if err := os.RemoveAll(subDir); err != nil {
		t.Fatal(err)
	}
	events, _, err = w.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce delete dir failed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 remove events after deleting directory, got %+v", events)
	}
	for _, ev := range events {
		if ev.Op != OpRemove {
			t.Errorf("expected OpRemove, got %s for %s", ev.Op, ev.Entry.Path)
		}
	}
}

func TestPollWatcherWatchChannelAndCancel(t *testing.T) {
	root := t.TempDir()
	w := NewPollWatcher(root, DefaultOptions(), 15*time.Millisecond)

	// Seed baseline.
	if _, _, err := w.ScanOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	ch, err := w.Watch(ctx)
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}

	notePath := filepath.Join(root, "live.md")
	mustWriteFile(t, notePath, []byte("live incremental note"))

	select {
	case batch, ok := <-ch:
		if !ok {
			t.Fatal("watch channel closed unexpectedly")
		}
		if len(batch) != 1 || batch[0].Op != OpCreate || batch[0].Entry.Path != notePath {
			t.Fatalf("unexpected watch batch: %+v", batch)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for watcher event")
	}

	cancel()
	// Channel must close promptly on cancellation.
	select {
	case _, ok := <-ch:
		if ok {
			// Drain one buffered batch if present, then ensure close.
			select {
			case _, ok2 := <-ch:
				if ok2 {
					t.Errorf("expected watch channel to close after cancel")
				}
			case <-time.After(500 * time.Millisecond):
				t.Errorf("timed out waiting for watch channel close")
			}
		}
	case <-time.After(500 * time.Millisecond):
		t.Errorf("timed out waiting for watch channel close")
	}
}
