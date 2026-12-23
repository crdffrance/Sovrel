package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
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
	mode           types.ObjectLockMode
	days           int
	client         *s3.Client
	bucket, prefix string
	pageExisted    atomic.Bool
	longReads      atomic.Int32
}

// tcpGuard also checks the actual endpoint selected by the AWS SDK, which may
// come from the standard AWS shared configuration rather than our YAML.
type tcpGuard struct {
	transport http.RoundTripper
	store     *s3Store
}

// Use successful GET response headers, including listings. This measures
// request latency rather than object size or time spent pacing the body.
// A single cold connection, failure or retry must not select a wider window.
func (s *s3Store) observeRead(d time.Duration) {
	for {
		prev := s.longReads.Load()
		next := min(4, prev+1)
		if d < 120*time.Millisecond {
			next = max(0, prev-1)
		}
		if next == prev || s.longReads.CompareAndSwap(prev, next) {
			return
		}
	}
}

func (s *s3Store) HighLatencyS3() bool { return s.longReads.Load() >= 2 }

func (g tcpGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !secureEndpoint(req.URL) {
		return nil, errors.New("S3 requires HTTPS (except loopback)")
	}
	if req.Method != http.MethodGet || g.store == nil {
		return g.transport.RoundTrip(req)
	}
	start := time.Now()
	resp, err := g.transport.RoundTrip(req)
	if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		g.store.observeRead(time.Since(start))
	}
	return resp, err
}
func secureEndpoint(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	loopback := (ip != nil && ip.IsLoopback()) || u.Hostname() == "localhost"
	return u.Scheme == "https" || (u.Scheme == "http" && loopback)
}

// privilegedAWSOverrides prevents inherited process variables from replacing
// the operating system trust store used by a system backup. The AWS SDK's
// ambient endpoint and credential variables are not loaded in this mode.
func privilegedAWSOverrides() error {
	for _, key := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if os.Getenv(key) != "" {
			return fmt.Errorf("privileged S3 access refuses %s; install the CA in the system trust store", key)
		}
	}
	return nil
}

func staticS3Config(region, access, secret, token string) aws.Config {
	return aws.Config{
		Region:      region,
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(access, secret, token)),
	}
}

// Keep the role provider's cache and refresh behaviour. A service does not
// load the user's shared AWS profile, even when the SDK suggests an IMDS error.
type serviceRole struct{ *ec2rolecreds.Provider }

func (r serviceRole) Retrieve(ctx context.Context) (aws.Credentials, error) {
	creds, err := r.Provider.Retrieve(ctx)
	if err != nil && ctx.Err() == nil {
		return creds, fmt.Errorf("system S3 access ignores shared AWS profiles; configure repository credentials, service environment variables or an EC2 role: %w", err)
	}
	return creds, err
}

// s3AWSConfig uses only configured or explicitly allowed credential sources
// for a system process. In particular it cannot execute a shared profile's
// credential_process or read a container token file named in the environment.
// Personal clients retain the normal AWS SDK profile and TLS behavior.
func s3AWSConfig(ctx context.Context, c Config, privileged bool) (aws.Config, error) {
	if privileged {
		if err := privilegedAWSOverrides(); err != nil {
			return aws.Config{}, err
		}
		region := c.Region
		if region == "" {
			region = "us-east-1"
		}
		if c.AccessKeyID != "" {
			return staticS3Config(region, c.AccessKeyID, c.SecretAccessKey, c.SessionToken), nil
		}
		access, secret, token := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), os.Getenv("AWS_SESSION_TOKEN")
		if (access == "") != (secret == "") || (token != "" && access == "") {
			return aws.Config{}, errors.New("system S3 access requires both AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
		}
		if access != "" {
			return staticS3Config(region, access, secret, token), nil
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy, transport.TLSClientConfig = nil, nil
		metadata := imds.New(imds.Options{
			Endpoint:          "http://169.254.169.254",
			ClientEnableState: imds.ClientEnabled,
			EnableFallback:    aws.FalseTernary, // Require IMDSv2.
			HTTPClient: &http.Client{
				Transport:     transport,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		})
		role := ec2rolecreds.New(func(o *ec2rolecreds.Options) { o.Client = metadata })
		return aws.Config{Region: region, Credentials: aws.NewCredentialsCache(serviceRole{role})}, nil
	}

	options := []func(*awsconfig.LoadOptions) error{}
	if c.Region != "" {
		options = append(options, awsconfig.WithRegion(c.Region))
	}
	if c.AccessKeyID != "" {
		// Personal clients retain SDK profile TLS settings and proxy support.
		options = append(options, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)))
	}
	loaded, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return aws.Config{}, err
	}
	if loaded.Region == "" {
		loaded.Region = "us-east-1"
	}
	return loaded, nil
}

func newS3(ctx context.Context, c Config) (Store, error) {
	privileged, err := privilegedS3Process()
	if err != nil {
		return nil, fmt.Errorf("determine S3 process privilege: %w", err)
	}
	return newS3WithPrivilege(ctx, c, privileged)
}

func newS3WithPrivilege(ctx context.Context, c Config, privileged bool) (Store, error) {
	if c.Bucket == "" || strings.ContainsAny(c.Bucket, "/\\:@?#") {
		return nil, errors.New("invalid S3 bucket")
	}
	cfg, err := s3AWSConfig(ctx, c, privileged)
	if err != nil {
		return nil, err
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
	result := &s3Store{bucket: c.Bucket, days: c.ObjectLockDays, mode: types.ObjectLockMode(strings.ToUpper(c.ObjectLockMode))}
	result.client = s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = c.PathStyle
		var transport *http.Transport
		if privileged {
			transport = http.DefaultTransport.(*http.Transport).Clone()
			transport.Proxy, transport.TLSClientConfig = nil, nil
		} else if configured, ok := cfg.HTTPClient.(*awshttp.BuildableClient); ok {
			// Preserve the SDK's TLS configuration for personal S3 endpoints.
			transport = configured.GetTransport()
		} else {
			transport = http.DefaultTransport.(*http.Transport).Clone()
		}
		transport.ResponseHeaderTimeout = 90 * time.Second
		transport.MaxIdleConns = 32
		transport.MaxIdleConnsPerHost = 16
		o.HTTPClient = &http.Client{Transport: tcpGuard{transport: transport, store: result}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if c.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.Endpoint)
		}
	})
	prefix := strings.TrimSuffix(c.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	result.prefix = prefix
	return result, nil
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

// PreferPageRead is only a prediction. After finding a duplicate page,
// authenticate subsequent page contents before attempting to create them.
// A miss switches back to conditional creation. Object Lock always needs
// the PUT and the explicit server retention check below.
func (s *s3Store) PreferPageRead() bool {
	return s.mode == "" && s.pageExisted.Load()
}
func (s *s3Store) PutNew(ctx context.Context, key string, value []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	input := &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key), Body: bytes.NewReader(value), IfNoneMatch: aws.String("*")}
	if s.mode != "" {
		sum := sha256.Sum256(value)
		input.ChecksumAlgorithm = types.ChecksumAlgorithmSha256
		input.ChecksumSHA256 = aws.String(base64.StdEncoding.EncodeToString(sum[:]))
		input.ObjectLockMode = s.mode
		input.ObjectLockRetainUntilDate = aws.Time(time.Now().UTC().Truncate(time.Second).AddDate(0, 0, s.days))
	}
	// Avoid waiting another round trip for HTTP 100 on new data packs.
	// Set this before signing. Keep conditional creation, Object Lock,
	// transport policy and the authenticated readback unchanged.
	_, err := s.client.PutObject(ctx, input, func(o *s3.Options) {
		if s.mode == "" && s.HighLatencyS3() && strings.HasPrefix(key, "packs/") {
			o.ContinueHeaderThresholdBytes = -1
		}
	})
	err = translate(err)
	if s.mode == "" && strings.HasPrefix(key, "pages/") && (err == nil || errors.Is(err, ErrExists)) {
		s.pageExisted.Store(err != nil)
	}
	if s.mode != "" && (err == nil || errors.Is(err, ErrExists)) {
		// A compatible endpoint may ignore retention headers. Fail closed even
		// when the write was retried after losing the first response.
		h, e := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: input.Key})
		if e != nil {
			return fmt.Errorf("confirm S3 Object Lock: %w", e)
		}
		until := aws.ToTime(h.ObjectLockRetainUntilDate)
		if h.ObjectLockMode != s.mode || !until.After(time.Now()) || err == nil && until.Before(*input.ObjectLockRetainUntilDate) || aws.ToString(h.VersionId) == "" || aws.ToString(h.VersionId) == "null" {
			return errors.New("S3 replica did not confirm the requested Object Lock retention")
		}
	}
	return err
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

func (*s3Store) StableManifestPages() bool { return true }
