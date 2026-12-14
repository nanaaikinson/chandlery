//go:build integration

package s3_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nanaaikinson/chandlery/storage"
	"github.com/nanaaikinson/chandlery/storage/s3"
)

// uploadDisk returns a Disk under its own prefix in the shared bucket.
func uploadDisk(t *testing.T) *s3.Disk {
	t.Helper()
	d, err := s3.New(bucket, s3.WithPrefix(fmt.Sprintf("uploads-%d/", prefixCounter.Add(1))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := d.EnsureBucket(context.Background()); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	return d
}

// send sends a signed request with its headers, overridden by extra, and
// the body; it returns the status and the ETag.
func send(t *testing.T, req storage.SignedRequest, body []byte, extra http.Header) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), req.Method, req.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range req.Headers {
		r.Header[k] = v
	}
	for k, v := range extra {
		r.Header[k] = v
	}
	// net/http sends the body's real length whatever the header says; set
	// ContentLength explicitly so a test can claim a different one.
	if cl := r.Header.Get("Content-Length"); cl != "" {
		var n int64
		fmt.Sscan(cl, &n)
		r.ContentLength = n
		if n != int64(len(body)) {
			r.Body = io.NopCloser(io.LimitReader(bytes.NewReader(body), n))
		}
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("ETag")
}

func TestPresignedPut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := uploadDisk(t)
	body := []byte("a small png, honestly")

	signed, err := d.PresignedPut(ctx, "a.png", time.Minute, storage.PutConstraints{ContentType: "image/png", ContentLength: int64(len(body))})
	if err != nil {
		t.Fatalf("PresignedPut: %v", err)
	}
	if signed.Method != http.MethodPut || signed.Headers.Get("Content-Type") != "image/png" || signed.Headers.Get("Content-Length") != fmt.Sprint(len(body)) {
		t.Fatalf("signed = %+v", signed)
	}

	t.Run("a body of another length is refused", func(t *testing.T) {
		bigger := append(bytes.Clone(body), "and then some"...)
		status, _ := send(t, signed, bigger, http.Header{"Content-Length": {fmt.Sprint(len(bigger))}})
		if status < 400 || status > 499 {
			t.Fatalf("a longer body was stored")
		}
	})

	t.Run("another Content-Type is refused", func(t *testing.T) {
		status, _ := send(t, signed, body, http.Header{"Content-Type": {"text/html"}})
		if status < 400 || status > 499 {
			t.Fatalf("a text/html upload was stored")
		}
	})

	t.Run("the agreed body is stored with the agreed type", func(t *testing.T) {
		if status, _ := send(t, signed, body, nil); status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		got, err := d.Get(ctx, "a.png")
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("Get = %q, %v", got, err)
		}
		if ct, _ := d.ContentType(ctx, "a.png"); ct != "image/png" {
			t.Errorf("stored type %q", ct)
		}
	})
}

func TestPresignedGet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := uploadDisk(t)
	if err := d.PutString(ctx, "page.html", "<html>hi</html>"); err != nil {
		t.Fatal(err)
	}
	u, err := d.PresignedGet(ctx, "page.html", time.Minute, storage.DownloadOptions{
		ContentType: "application/octet-stream", ContentDisposition: `attachment; filename="page.html"`,
	})
	if err != nil {
		t.Fatalf("PresignedGet: %v", err)
	}
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK ||
		resp.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("status %d type %q disposition %q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"))
	}
}

func TestMultipartUpload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := uploadDisk(t)
	const partSize = 5 << 20 // S3's smallest part, except the last
	part1 := bytes.Repeat([]byte("a"), partSize)
	part2 := []byte("the end")

	id, err := d.CreateMultipartUpload(ctx, "video.mp4", "video/mp4")
	if err != nil || id == "" {
		t.Fatalf("CreateMultipartUpload = %q, %v", id, err)
	}

	sign := func(n int, size int64) storage.SignedRequest {
		t.Helper()
		r, err := d.PresignedUploadPart(ctx, "video.mp4", id, n, size, time.Minute)
		if err != nil {
			t.Fatalf("PresignedUploadPart(%d): %v", n, err)
		}
		return r
	}

	t.Run("a part of the wrong size is refused", func(t *testing.T) {
		if status, _ := send(t, sign(1, partSize), part1[:partSize-1], http.Header{"Content-Length": {fmt.Sprint(partSize - 1)}}); status < 400 || status > 499 {
			t.Fatalf("a short part was stored")
		}
	})

	if status, etag := send(t, sign(1, partSize), part1, nil); status != http.StatusOK || etag == "" {
		t.Fatalf("part 1: status %d etag %q", status, etag)
	}

	t.Run("a resuming client sees which parts arrived", func(t *testing.T) {
		parts, err := d.ListUploadedParts(ctx, "video.mp4", id)
		if err != nil || len(parts) != 1 || parts[0].Number != 1 || parts[0].Size != partSize || parts[0].ETag == "" {
			t.Fatalf("ListUploadedParts = %+v, %v", parts, err)
		}
	})

	if status, _ := send(t, sign(2, int64(len(part2))), part2, nil); status != http.StatusOK {
		t.Fatalf("part 2: status %d", status)
	}
	parts, err := d.ListUploadedParts(ctx, "video.mp4", id)
	if err != nil || len(parts) != 2 {
		t.Fatalf("ListUploadedParts = %+v, %v", parts, err)
	}
	if err := d.CompleteMultipartUpload(ctx, "video.mp4", id, []storage.UploadedPart{parts[1], parts[0]}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	if size, err := d.Size(ctx, "video.mp4"); err != nil || size != int64(partSize+len(part2)) {
		t.Errorf("Size = %d, %v", size, err)
	}
	if ct, _ := d.ContentType(ctx, "video.mp4"); ct != "video/mp4" {
		t.Errorf("stored type %q", ct)
	}

	t.Run("a completed upload is gone", func(t *testing.T) {
		if _, err := d.ListUploadedParts(ctx, "video.mp4", id); !errors.Is(err, storage.ErrUploadNotFound) {
			t.Errorf("ListUploadedParts after complete: %v", err)
		}
	})
}

func TestAbortMultipartUpload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := uploadDisk(t)
	id, err := d.CreateMultipartUpload(ctx, "gone.bin", "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AbortMultipartUpload(ctx, "gone.bin", id); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if err := d.AbortMultipartUpload(ctx, "gone.bin", id); err != nil {
		t.Errorf("aborting twice: %v", err)
	}
	if _, err := d.ListUploadedParts(ctx, "gone.bin", id); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("ListUploadedParts after abort: %v", err)
	}
	if _, err := d.PresignedUploadPart(ctx, "gone.bin", id, 0, 0, time.Minute); err == nil {
		t.Error("part 0 was signed")
	}
}

func TestSetLifecycleRules(t *testing.T) {
	// Not parallel: lifecycle configuration is per bucket, so this owns
	// the shared bucket's rules while it runs.
	ctx := context.Background()
	d := uploadDisk(t)
	if err := d.SetLifecycleRules(ctx,
		storage.LifecycleRule{ID: "staging", Prefix: "staging/", ExpireAfterDays: 1, AbortIncompleteMultipartAfterDays: 1},
		storage.LifecycleRule{ID: "tmp", Prefix: "tmp/", ExpireAfterDays: 7},
	); err != nil {
		t.Fatalf("SetLifecycleRules: %v", err)
	}
	// Replacing one rule keeps the other.
	if err := d.SetLifecycleRules(ctx, storage.LifecycleRule{ID: "tmp", Prefix: "tmp/", ExpireAfterDays: 3}); err != nil {
		t.Fatalf("SetLifecycleRules again: %v", err)
	}
	ids, err := d.LifecycleRuleIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "staging,tmp" {
		t.Errorf("rules = %v", ids)
	}
	if err := d.SetLifecycleRules(ctx, storage.LifecycleRule{ID: "noop"}); err == nil {
		t.Error("a rule that does nothing was accepted")
	}
}
