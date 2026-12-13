package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

func randomName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type s3Store struct {
	client         *s3.Client
	bucket, prefix string
}

// tcpGuard also checks the actual endpoint selected by the AWS SDK, which may
// come from the standard AWS shared configuration rather than our YAML.
type tcpGuard struct{ transport http.RoundTripper }

func (g tcpGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !secureEndpoint(req.URL) {
		return nil, errors.New("S3 requires HTTPS (except loopback)")
	}
	return g.transport.RoundTrip(req)
}
func secureEndpoint(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	loopback := (ip != nil && ip.IsLoopback()) || u.Hostname() == "localhost"
	return u.Scheme == "https" || (u.Scheme == "http" && loopback)
}

func newS3(ctx context.Context, c Config) (Store, error) {
	if c.Bucket == "" || strings.ContainsAny(c.Bucket, "/\\:@?#") {
		return nil, errors.New("invalid S3 bucket")
	}
	opt := []func(*awsconfig.LoadOptions) error{}
	if c.Region != "" {
		opt = append(opt, awsconfig.WithRegion(c.Region))
	}
	if c.AccessKeyID != "" {
		opt = append(opt, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)))
	}
	// MEGA S4 and other providers do not implement every AWS optional checksum.
	// Objects have authenticated encryption and are read back after writing.
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opt...)
	if err != nil {
		return nil, err
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	cfg.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid S3 endpoint")
		}
		if !secureEndpoint(u) {
			return nil, errors.New("S3 endpoint requires HTTPS (HTTP is permitted on loopback for tests)")
		}
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = c.PathStyle
		var transport *http.Transport
		if configured, ok := cfg.HTTPClient.(*awshttp.BuildableClient); ok {
			// Preserve the SDK's TLS configuration for private S3 endpoints.
			transport = configured.GetTransport()
		} else {
			transport = http.DefaultTransport.(*http.Transport).Clone()
		}
		transport.ResponseHeaderTimeout = 90 * time.Second
		transport.MaxIdleConns = 32
		transport.MaxIdleConnsPerHost = 16
		o.HTTPClient = &http.Client{Transport: tcpGuard{transport}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if c.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.Endpoint)
		}
	})
	prefix := strings.TrimSuffix(c.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	return &s3Store{client, c.Bucket, prefix}, nil
}

// ObjectVersion describes the revision observed by one S3 response.
type ObjectVersion struct {
	ETag     string
	Size     int64
	Modified time.Time
}

type VersionedMetadata interface {
	ListVersions(context.Context, string) (map[string]ObjectVersion, error)
	GetVersion(context.Context, string) ([]byte, ObjectVersion, error)
}

func (s *s3Store) Get(ctx context.Context, key string) ([]byte, error) {
	data, _, err := s.GetVersion(ctx, key)
	return data, err
}

func (s *s3Store) GetVersion(ctx context.Context, key string) ([]byte, ObjectVersion, error) {
	if err := validate(key); err != nil {
		return nil, ObjectVersion{}, err
	}
	res, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	if err != nil {
		return nil, ObjectVersion{}, translate(err)
	}
	defer res.Body.Close()
	size := aws.ToInt64(res.ContentLength)
	data, err := readObject(res.Body, size, maxObjectSizeForKey(key))
	return data, ObjectVersion{aws.ToString(res.ETag), size, aws.ToTime(res.LastModified).UTC()}, err
}
func (s *s3Store) PutNew(ctx context.Context, key string, value []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key), Body: bytes.NewReader(value), IfNoneMatch: aws.String("*")})
	return translate(err)
}
func (s *s3Store) Delete(ctx context.Context, key string) error {
	if err := validate(key); err != nil {
		return err
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	return translate(err)
}

func (s *s3Store) checkAccess(ctx context.Context) error {
	_, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: &s.bucket, Prefix: aws.String(s.prefix), MaxKeys: aws.Int32(1),
	})
	return translate(err)
}

func (s *s3Store) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	err := s.listObjects(ctx, prefix, func(key string, _ ObjectVersion) { keys = append(keys, key) })
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *s3Store) ListVersions(ctx context.Context, prefix string) (map[string]ObjectVersion, error) {
	objects := make(map[string]ObjectVersion)
	err := s.listObjects(ctx, prefix, func(key string, version ObjectVersion) { objects[key] = version })
	return objects, err
}

func (s *s3Store) listObjects(ctx context.Context, prefix string, visit func(string, ObjectVersion)) error {
	if err := validatePrefix(prefix); err != nil {
		return err
	}
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: aws.String(s.prefix + prefix)})
	var previousToken string
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			full := aws.ToString(obj.Key)
			if !strings.HasPrefix(full, s.prefix+prefix) {
				return errors.New("S3 returned an object outside requested prefix")
			}
			key := strings.TrimPrefix(full, s.prefix)
			if err = validate(key); err != nil {
				return err
			}
			visit(key, ObjectVersion{aws.ToString(obj.ETag), aws.ToInt64(obj.Size), aws.ToTime(obj.LastModified).UTC()})
		}
		token := aws.ToString(page.NextContinuationToken)
		if aws.ToBool(page.IsTruncated) && (token == "" || token == previousToken) {
			return errors.New("incomplete S3 pagination")
		}
		previousToken = token
	}
	return nil
}
func translate(err error) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "PreconditionFailed", "412":
			return fmt.Errorf("%w: %w", ErrExists, err)
		case "NoSuchKey", "NotFound", "404":
			return fmt.Errorf("%w: %w", ErrNotFound, err)
		}
	}
	return err
}

func (s *s3Store) Replace(ctx context.Context, key string, old, next []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	path := s.prefix + key
	res, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &path})
	if err != nil {
		return translate(err)
	}
	actual, err := io.ReadAll(io.LimitReader(res.Body, int64(len(old))+1))
	res.Body.Close()
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, old) {
		return ErrConflict
	}
	if res.ETag == nil || *res.ETag == "" {
		return errors.New("S3 omitted ETag required for conditional replacement")
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &path, Body: bytes.NewReader(next), IfMatch: res.ETag})
	var api smithy.APIError
	if errors.As(err, &api) && (api.ErrorCode() == "ConditionalRequestConflict" || api.ErrorCode() == "PreconditionFailed" || api.ErrorCode() == "412") {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}
