//go:build integration

package s3_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nanaaikinson/chandlery/storage"
	"github.com/nanaaikinson/chandlery/storage/s3"
)

const bucket = "conformance"

// prefixCounter gives every factory call its own namespace, so
// storage.TestConformance's subtests can run in parallel against the one
// shared bucket without their keys colliding — mirrors
// cache/redis/redis_integration_test.go's own prefixCounter.
var prefixCounter atomic.Int64

func TestConformance(t *testing.T) {
	t.Parallel()

	setupDisk, err := s3.New(bucket)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := setupDisk.EnsureBucket(context.Background()); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}

	storage.TestConformance(t, func() (storage.Disk, func()) {
		prefix := fmt.Sprintf("conformance-%d/", prefixCounter.Add(1))
		d, err := s3.New(bucket, s3.WithPrefix(prefix))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return d, func() {}
	})
}

func TestDeleteDirectoryRequiresPrefix(t *testing.T) {
	t.Parallel()

	d, err := s3.New(bucket)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := d.DeleteDirectory(context.Background(), "anything"); !errors.Is(err, storage.ErrNoPrefix) {
		t.Fatalf("DeleteDirectory (no prefix) = %v, want %v", err, storage.ErrNoPrefix)
	}
}

// TestDeleteMany deletes more keys than one bulk request holds (1000), on
// a prefixed disk, and leaves keys it wasn't given alone.
func TestDeleteMany(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	setup, err := s3.New(bucket)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := setup.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	d, err := s3.New(bucket, s3.WithPrefix(fmt.Sprintf("delete-many-%d/", prefixCounter.Add(1))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var paths []string
	for i := range 1203 {
		p := fmt.Sprintf("files/%04d.txt", i)
		if err := d.PutString(ctx, p, "x"); err != nil {
			t.Fatalf("PutString: %v", err)
		}
		paths = append(paths, p)
	}
	if err := d.PutString(ctx, "keep.txt", "x"); err != nil {
		t.Fatalf("PutString: %v", err)
	}

	// A path that never existed is no error, as with one path.
	if err := d.Delete(ctx, append(paths, "files/never-existed.txt")...); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	left, err := d.AllFiles(ctx, "files")
	if err != nil {
		t.Fatalf("AllFiles: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("%d files left after Delete, e.g. %s", len(left), left[0])
	}
	if exists, _ := d.Exists(ctx, "keep.txt"); !exists {
		t.Error("keep.txt was deleted")
	}
	if err := d.Delete(ctx); err != nil {
		t.Errorf("Delete(): %v", err)
	}
}

// TestDeleteManyCancelled stops when its context is cancelled and says so.
func TestDeleteManyCancelled(t *testing.T) {
	t.Parallel()
	d, err := s3.New(bucket)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Delete(ctx, "a.txt", "b.txt"); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete(cancelled) = %v, want context.Canceled", err)
	}
}
