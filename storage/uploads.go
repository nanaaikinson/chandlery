package storage

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// The interfaces below are optional capabilities beyond Disk: direct
// client uploads that the store itself constrains, resumable multipart
// uploads, and bucket lifecycle rules. storage/s3 implements all three;
// storage/local has no native equivalent and implements none. Check for one
// with a type assertion on the Disk you hold, or depend on the backend's
// concrete type.

// ErrUploadNotFound is returned when a multipart upload ID doesn't name an
// upload in progress: it was completed, aborted, expired by a lifecycle
// rule, or never existed.
var ErrUploadNotFound = errors.New("storage: multipart upload not found")

// SignedRequest is a presigned request a client sends directly to the
// store: Method to URL, with exactly Headers. A signed header the client
// changes or leaves out makes the store reject the request, which is how
// PutConstraints are enforced.
type SignedRequest struct {
	Method  string
	URL     string
	Headers http.Header
}

// PutConstraints are what a presigned upload is bound to. A zero field
// isn't constrained.
type PutConstraints struct {
	// ContentType is the only Content-Type the client may send; it is also
	// the type the object is stored with.
	ContentType string
	// ContentLength is the exact size, in bytes, the body must have.
	ContentLength int64
}

// DownloadOptions override what a presigned download is served as,
// whatever metadata the object was stored with. A zero field keeps the
// stored value.
type DownloadOptions struct {
	// ContentType is the Content-Type the response carries.
	ContentType string
	// ContentDisposition is the Content-Disposition the response carries:
	// `attachment; filename="photo.jpg"` makes a browser save the file
	// rather than render it.
	ContentDisposition string
}

// ConstrainedUploader mints presigned uploads and downloads whose size and
// type the store itself enforces, so a client can't PUT more, or something
// else, than the caller agreed to.
type ConstrainedUploader interface {
	// PresignedPut returns a request the client sends to upload path
	// directly, bound to c.
	PresignedPut(ctx context.Context, path string, expiration time.Duration, c PutConstraints) (SignedRequest, error)
	// PresignedGet returns a time-limited download URL for path, served
	// with o's overrides.
	PresignedGet(ctx context.Context, path string, expiration time.Duration, o DownloadOptions) (string, error)
}

// UploadedPart is one part of a multipart upload.
type UploadedPart struct {
	// Number is the part's position, from 1.
	Number int
	// Size is its size in bytes.
	Size int64
	// ETag is the store's tag for the part, needed to complete the upload.
	ETag string
}

// MultipartUploader runs resumable multipart uploads: the client sends a
// large file as numbered parts, each to its own presigned URL, in any order
// and in parallel, retrying only the parts that fail. The server never
// sees the bytes. Parts of an upload never completed or aborted are kept
// (and billed) until a lifecycle rule removes them; see LifecycleManager.
type MultipartUploader interface {
	// CreateMultipartUpload starts an upload to path and returns its ID.
	// The object is stored with contentType.
	CreateMultipartUpload(ctx context.Context, path, contentType string) (uploadID string, err error)
	// PresignedUploadPart returns a request the client sends to upload part
	// number partNumber (1 to 10,000). A partSize above zero binds the
	// part's body to exactly that many bytes.
	PresignedUploadPart(ctx context.Context, path, uploadID string, partNumber int, partSize int64, expiration time.Duration) (SignedRequest, error)
	// ListUploadedParts returns the parts the store has received so far,
	// by number: what a client resuming the upload can skip.
	ListUploadedParts(ctx context.Context, path, uploadID string) ([]UploadedPart, error)
	// CompleteMultipartUpload joins parts, in number order, into the object
	// at path.
	CompleteMultipartUpload(ctx context.Context, path, uploadID string, parts []UploadedPart) error
	// AbortMultipartUpload discards the upload and every part received.
	// Aborting an upload that is already gone is not an error.
	AbortMultipartUpload(ctx context.Context, path, uploadID string) error
}

// LifecycleRule is a bucket rule the store applies itself, on its own
// schedule (typically daily), with no process running.
type LifecycleRule struct {
	// ID names the rule. Setting a rule replaces the one with the same ID
	// and keeps the bucket's other rules.
	ID string
	// Prefix limits the rule to paths under it, relative to the Disk.
	Prefix string
	// ExpireAfterDays deletes objects that many days after they were
	// written; 0 doesn't expire objects.
	ExpireAfterDays int
	// AbortIncompleteMultipartAfterDays discards multipart uploads not
	// completed that many days after they started; 0 doesn't.
	AbortIncompleteMultipartAfterDays int
}

// LifecycleManager sets bucket lifecycle rules.
type LifecycleManager interface {
	// SetLifecycleRules adds rules to the bucket, replacing any existing
	// rule with the same ID and keeping the others.
	SetLifecycleRules(ctx context.Context, rules ...LifecycleRule) error
}
