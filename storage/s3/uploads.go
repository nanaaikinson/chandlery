package s3

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/lifecycle"

	"github.com/nanaaikinson/chandlery/storage"
)

var (
	_ storage.ConstrainedUploader = (*Disk)(nil)
	_ storage.MultipartUploader   = (*Disk)(nil)
	_ storage.LifecycleManager    = (*Disk)(nil)
)

// S3's limits on multipart part numbers.
const (
	minPartNumber = 1
	maxPartNumber = 10000
)

// constraintHeaders are the headers a presigned request is bound to. SigV4
// signs every header present when signing (minio-go ignores only
// Authorization, User-Agent and Accept-Encoding), so the store rejects a
// request whose Content-Type or Content-Length differs.
func constraintHeaders(c storage.PutConstraints) http.Header {
	h := http.Header{}
	if c.ContentType != "" {
		h.Set("Content-Type", c.ContentType)
	}
	if c.ContentLength > 0 {
		h.Set("Content-Length", strconv.FormatInt(c.ContentLength, 10))
	}
	return h
}

// PresignedPut returns a SigV4-signed PUT for p bound to c: the store
// rejects a body of any other length, or any other Content-Type.
func (d *Disk) PresignedPut(ctx context.Context, p string, expiration time.Duration, c storage.PutConstraints) (storage.SignedRequest, error) {
	h := constraintHeaders(c)
	u, err := d.client.PresignHeader(ctx, http.MethodPut, d.bucket, d.key(p), expiration, url.Values{}, h)
	if err != nil {
		return storage.SignedRequest{}, fmt.Errorf("storage/s3: signing %s: %w", p, err)
	}
	return storage.SignedRequest{Method: http.MethodPut, URL: u.String(), Headers: h}, nil
}

// PresignedGet returns a signed GET for p whose response carries o's
// Content-Type and Content-Disposition, through S3's response-content-*
// overrides.
func (d *Disk) PresignedGet(ctx context.Context, p string, expiration time.Duration, o storage.DownloadOptions) (string, error) {
	params := url.Values{}
	if o.ContentType != "" {
		params.Set("response-content-type", o.ContentType)
	}
	if o.ContentDisposition != "" {
		params.Set("response-content-disposition", o.ContentDisposition)
	}
	u, err := d.client.PresignedGetObject(ctx, d.bucket, d.key(p), expiration, params)
	if err != nil {
		return "", fmt.Errorf("storage/s3: signing %s: %w", p, err)
	}
	return u.String(), nil
}

func (d *Disk) core() minio.Core { return minio.Core{Client: d.client} }

// CreateMultipartUpload starts a multipart upload to p.
func (d *Disk) CreateMultipartUpload(ctx context.Context, p, contentType string) (string, error) {
	id, err := d.core().NewMultipartUpload(ctx, d.bucket, d.key(p), minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return "", fmt.Errorf("storage/s3: starting upload to %s: %w", p, err)
	}
	return id, nil
}

// PresignedUploadPart returns a signed PUT for one part of an upload.
func (d *Disk) PresignedUploadPart(ctx context.Context, p, uploadID string, partNumber int, partSize int64, expiration time.Duration) (storage.SignedRequest, error) {
	if partNumber < minPartNumber || partNumber > maxPartNumber {
		return storage.SignedRequest{}, fmt.Errorf("storage/s3: part number %d out of range %d-%d", partNumber, minPartNumber, maxPartNumber)
	}
	if uploadID == "" {
		return storage.SignedRequest{}, storage.ErrUploadNotFound
	}
	params := url.Values{}
	params.Set("partNumber", strconv.Itoa(partNumber))
	params.Set("uploadId", uploadID)
	h := constraintHeaders(storage.PutConstraints{ContentLength: partSize})
	u, err := d.client.PresignHeader(ctx, http.MethodPut, d.bucket, d.key(p), expiration, params, h)
	if err != nil {
		return storage.SignedRequest{}, fmt.Errorf("storage/s3: signing part %d of %s: %w", partNumber, p, err)
	}
	return storage.SignedRequest{Method: http.MethodPut, URL: u.String(), Headers: h}, nil
}

// ListUploadedParts returns the parts received so far, by number.
func (d *Disk) ListUploadedParts(ctx context.Context, p, uploadID string) ([]storage.UploadedPart, error) {
	var parts []storage.UploadedPart
	marker := 0
	for {
		res, err := d.core().ListObjectParts(ctx, d.bucket, d.key(p), uploadID, marker, 1000)
		if err != nil {
			return nil, translateUploadErr(p, err)
		}
		for _, part := range res.ObjectParts {
			parts = append(parts, storage.UploadedPart{Number: part.PartNumber, Size: part.Size, ETag: part.ETag})
		}
		if !res.IsTruncated {
			break
		}
		marker = res.NextPartNumberMarker
	}
	slices.SortFunc(parts, func(a, b storage.UploadedPart) int { return a.Number - b.Number })
	return parts, nil
}

// CompleteMultipartUpload joins parts into the object at p.
func (d *Disk) CompleteMultipartUpload(ctx context.Context, p, uploadID string, parts []storage.UploadedPart) error {
	complete := make([]minio.CompletePart, len(parts))
	for i, part := range parts {
		complete[i] = minio.CompletePart{PartNumber: part.Number, ETag: part.ETag}
	}
	slices.SortFunc(complete, func(a, b minio.CompletePart) int { return a.PartNumber - b.PartNumber })
	if _, err := d.core().CompleteMultipartUpload(ctx, d.bucket, d.key(p), uploadID, complete, minio.PutObjectOptions{}); err != nil {
		return translateUploadErr(p, err)
	}
	return nil
}

// AbortMultipartUpload discards an upload; one already gone is fine.
func (d *Disk) AbortMultipartUpload(ctx context.Context, p, uploadID string) error {
	err := d.core().AbortMultipartUpload(ctx, d.bucket, d.key(p), uploadID)
	if err != nil && !errors.Is(translateUploadErr(p, err), storage.ErrUploadNotFound) {
		return fmt.Errorf("storage/s3: aborting upload to %s: %w", p, err)
	}
	return nil
}

// translateUploadErr maps S3's NoSuchUpload to storage.ErrUploadNotFound.
func translateUploadErr(p string, err error) error {
	if minio.ToErrorResponse(err).Code == "NoSuchUpload" {
		return storage.ErrUploadNotFound
	}
	return fmt.Errorf("storage/s3: %s: %w", p, err)
}

// SetLifecycleRules adds rules to the bucket's lifecycle configuration,
// replacing rules with the same IDs and keeping the rest. Prefixes are
// relative to the Disk's own prefix. The read-modify-write isn't atomic:
// two processes setting different rules at the same moment can lose one,
// so set rules from one place (a deploy step, or startup of one service).
func (d *Disk) SetLifecycleRules(ctx context.Context, rules ...storage.LifecycleRule) error {
	cfg, err := d.client.GetBucketLifecycle(ctx, d.bucket)
	if err != nil {
		if code := minio.ToErrorResponse(err).Code; code != "NoSuchLifecycleConfiguration" {
			return fmt.Errorf("storage/s3: reading lifecycle of %s: %w", d.bucket, err)
		}
		cfg = lifecycle.NewConfiguration()
	}
	for _, r := range rules {
		if r.ID == "" {
			return errors.New("storage/s3: lifecycle rule needs an ID")
		}
		if r.ExpireAfterDays <= 0 && r.AbortIncompleteMultipartAfterDays <= 0 {
			return fmt.Errorf("storage/s3: lifecycle rule %s does nothing", r.ID)
		}
		rule := lifecycle.Rule{
			ID:         r.ID,
			Status:     "Enabled",
			RuleFilter: lifecycle.Filter{Prefix: d.key(r.Prefix)},
		}
		if r.ExpireAfterDays > 0 {
			rule.Expiration = lifecycle.Expiration{Days: lifecycle.ExpirationDays(r.ExpireAfterDays)}
		}
		if r.AbortIncompleteMultipartAfterDays > 0 {
			rule.AbortIncompleteMultipartUpload = lifecycle.AbortIncompleteMultipartUpload{
				DaysAfterInitiation: lifecycle.ExpirationDays(r.AbortIncompleteMultipartAfterDays),
			}
		}
		cfg.Rules = slices.DeleteFunc(cfg.Rules, func(x lifecycle.Rule) bool { return x.ID == r.ID })
		cfg.Rules = append(cfg.Rules, rule)
	}
	if err := d.client.SetBucketLifecycle(ctx, d.bucket, cfg); err != nil {
		return fmt.Errorf("storage/s3: setting lifecycle of %s: %w", d.bucket, err)
	}
	return nil
}
