package s3

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nanaaikinson/chandlery/storage"
)

func TestConstraintHeaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		c    storage.PutConstraints
		want http.Header
	}{
		{storage.PutConstraints{}, http.Header{}},
		{storage.PutConstraints{ContentType: "image/png"}, http.Header{"Content-Type": {"image/png"}}},
		{storage.PutConstraints{ContentLength: 42}, http.Header{"Content-Length": {"42"}}},
		{storage.PutConstraints{ContentType: "video/mp4", ContentLength: 5 << 20},
			http.Header{"Content-Type": {"video/mp4"}, "Content-Length": {"5242880"}}},
	} {
		got := constraintHeaders(tc.c)
		if len(got) != len(tc.want) {
			t.Errorf("%+v: headers %v, want %v", tc.c, got, tc.want)
			continue
		}
		for k := range tc.want {
			if got.Get(k) != tc.want.Get(k) {
				t.Errorf("%+v: %s = %q, want %q", tc.c, k, got.Get(k), tc.want.Get(k))
			}
		}
	}
}

func TestPresignedUploadPartChecksItsArguments(t *testing.T) {
	t.Parallel()
	// A region set means signing needs no network round trip.
	d, err := NewDisk(Config{Endpoint: "127.0.0.1:1", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1"}, "test-bucket")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, n := range []int{0, -1, 10001} {
		if _, err := d.PresignedUploadPart(ctx, "f", "id", n, 0, time.Minute); err == nil {
			t.Errorf("part %d was signed", n)
		}
	}
	if _, err := d.PresignedUploadPart(ctx, "f", "", 1, 0, time.Minute); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("empty upload ID: %v", err)
	}
	r, err := d.PresignedUploadPart(ctx, "f", "id", 3, 100, time.Minute)
	if err != nil || r.Method != http.MethodPut || r.Headers.Get("Content-Length") != "100" {
		t.Errorf("part 3: %+v, %v", r, err)
	}
}
