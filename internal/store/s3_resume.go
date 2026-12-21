package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const maxSuffixReads = 2

// A range request must identify exactly one revision. Never turn a weak,
// malformed or wildcard response tag into an If-Match header.
func strongTag(tag string) bool {
	if len(tag) < 3 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		c := tag[i]
		if c < 0x21 || c >= 0x7f || c == '"' {
			return false
		}
	}
	return true
}

func objectStatus(res *s3.GetObjectOutput) int {
	if r, ok := awsmiddleware.GetRawResponse(res.ResultMetadata).(*smithyhttp.Response); ok && r != nil && r.Response != nil {
		return r.StatusCode
	}
	return 0
}

// ReadAttempt holds only the partial repository bytes of a single immutable read.
// Each call makes one store operation. The caller still owns retries, backoff,
// repository identity and lock validation before the next attempt.
type ReadAttempt struct {
	partial  *s3Prefix
	requests int
}

type s3Prefix struct {
	bucket, key, tag, version string
	modified                  time.Time
	size                      int64
	data                      bytes.Buffer
}

// Get is called by one goroutine for one key. Mirrors and other backends
// retain their own read policies. Mutable and control objects never resume.
func (a *ReadAttempt) Get(ctx context.Context, backend Store, key string) ([]byte, error) {
	s, ok := backend.(*s3Store)
	if !ok || !(strings.HasPrefix(key, "packs/") || strings.HasPrefix(key, "indexes/") || strings.HasPrefix(key, "pages/") || strings.HasPrefix(key, "snapshots/")) || a.requests >= maxSuffixReads {
		a.partial = nil
		return backend.Get(ctx, key)
	}
	if err := validate(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	input := &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)}
	p := a.partial
	a.partial = nil
	if p != nil {
		if p.bucket != s.bucket || p.key != *input.Key {
			return nil, ErrConflict
		}
		input.IfMatch = &p.tag
		input.Range = aws.String(fmt.Sprintf("bytes=%d-", p.data.Len()))
		a.requests++
	}
	res, err := s.client.GetObject(ctx, input)
	if err != nil {
		err = translate(err)
		if p != nil {
			if errors.Is(err, ErrExists) {
				return nil, ErrConflict
			}
			var status interface{ HTTPStatusCode() int }
			if errors.As(err, &status) && (status.HTTPStatusCode() == http.StatusRequestedRangeNotSatisfiable || status.HTTPStatusCode() == http.StatusNotImplemented) {
				// Drop the prefix and let the next validated retry start over.
				a.requests = maxSuffixReads
				return nil, fmt.Errorf("S3 byte range unsupported: %w", io.ErrUnexpectedEOF)
			}
		}
		return nil, err
	}
	defer res.Body.Close()
	size, limit := aws.ToInt64(res.ContentLength), maxObjectSizeForKey(key)
	if size > limit {
		return nil, errors.New("repository object exceeds size limit")
	}
	if p == nil {
		// Do not retain a potentially huge legacy manifest over backoff.
		if size < 64<<10 || size > 16<<20 || !strongTag(aws.ToString(res.ETag)) || res.ContentEncoding != nil || res.ContentRange != nil || objectStatus(res) != http.StatusOK {
			return readObject(res.Body, size, limit)
		}
		p = &s3Prefix{bucket: s.bucket, key: *input.Key, tag: *res.ETag, version: aws.ToString(res.VersionId), modified: aws.ToTime(res.LastModified), size: size}
		p.data.Grow(int(min(size+bytes.MinRead, 12<<20)))
	} else {
		if aws.ToString(res.ETag) != p.tag || aws.ToString(res.VersionId) != p.version || !aws.ToTime(res.LastModified).Equal(p.modified) || res.ContentEncoding != nil {
			return nil, ErrConflict
		}
		offset := p.data.Len()
		// Compatible servers may ignore Range. Discard the partial bytes before
		// accepting an exact full response for the same revision.
		if objectStatus(res) == http.StatusOK && res.ContentRange == nil && size == p.size {
			p.data.Reset()
		} else if objectStatus(res) != http.StatusPartialContent || aws.ToString(res.ContentRange) != fmt.Sprintf("bytes %d-%d/%d", offset, p.size-1, p.size) || size != p.size-int64(offset) {
			return nil, errors.New("S3 returned an inconsistent byte range")
		}
	}
	n, err := io.Copy(&p.data, io.LimitReader(res.Body, size+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if n > size {
		return nil, errors.New("S3 returned more bytes than declared")
	}
	if n == size && err == nil {
		return p.data.Bytes(), nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	if n > 0 && n < size && a.requests < maxSuffixReads && Transient(err) {
		a.partial = p
	}
	return nil, err
}
