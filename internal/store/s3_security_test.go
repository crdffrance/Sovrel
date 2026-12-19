package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

func clearS3TestEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"AWS_PROFILE", "AWS_CA_BUNDLE", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func TestPrivilegedS3InlineCredentialsIgnoreAmbientAWSConfig(t *testing.T) {
	clearS3TestEnvironment(t)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "untrusted-config"))
	t.Setenv("AWS_ENDPOINT_URL_S3", "https://attacker.example.invalid")
	t.Setenv("AWS_CA_BUNDLE", filepath.Join(t.TempDir(), "untrusted-ca.pem"))
	t.Setenv("HTTPS_PROXY", "http://attacker.example.invalid:8080")
	endpoint := "https://storage.example.invalid"
	config := Config{Bucket: "test-bucket", Region: "eu-west-1", Endpoint: endpoint, AccessKeyID: "inline-access", SecretAccessKey: "inline-secret"}
	store, err := newS3WithPrivilege(t.Context(), config, true)
	if err != nil {
		t.Fatal(err)
	}
	opts := store.(*s3Store).client.Options()
	if opts.BaseEndpoint == nil || *opts.BaseEndpoint != endpoint {
		t.Fatalf("untrusted endpoint replaced the configured endpoint: %v", opts.BaseEndpoint)
	}
	keys, err := opts.Credentials.Retrieve(t.Context())
	if err != nil || keys.AccessKeyID != config.AccessKeyID || keys.SecretAccessKey != config.SecretAccessKey {
		t.Fatalf("inline credentials were replaced by ambient AWS config: %v", err)
	}
	client, ok := opts.HTTPClient.(*http.Client)
	if !ok {
		t.Fatalf("unexpected S3 HTTP client %T", opts.HTTPClient)
	}
	guard, ok := client.Transport.(tcpGuard)
	if !ok {
		t.Fatalf("missing S3 endpoint guard: %T", client.Transport)
	}
	transport, ok := guard.transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatal("privileged S3 transport inherited a proxy")
	}
	config.Endpoint = ""
	defaultEndpoint, err := newS3WithPrivilege(t.Context(), config, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := defaultEndpoint.(*s3Store).client.Options().BaseEndpoint; got != nil {
		t.Fatalf("privileged S3 inherited an ambient endpoint: %q", *got)
	}
}

func TestPrivilegedS3DoesNotRunSharedCredentialProcess(t *testing.T) {
	clearS3TestEnvironment(t)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "missing-credentials"))
	t.Setenv("AWS_PROFILE", "default")
	marker := filepath.Join(t.TempDir(), "process-ran")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "config")
	command := executable
	if strings.ContainsAny(executable, " \t\"") {
		if runtime.GOOS == "windows" {
			t.Skip("credential_process fixture needs a Windows test executable path without spaces")
		}
		command = "\"" + executable + "\""
	}
	command += " -test.run=TestS3CredentialProcessChild"
	if err := os.WriteFile(profile, []byte("[default]\ncredential_process = "+command+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", profile)
	t.Setenv("SOVREL_CREDENTIAL_PROCESS_MARKER", marker)

	// Prove the fixture is executable by the ordinary SDK profile path.
	ordinary, err := s3AWSConfig(t.Context(), Config{Region: "eu-west-1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ordinary.Credentials.Retrieve(t.Context())
	if err != nil || keys.AccessKeyID != "from-process" {
		t.Fatalf("credential process fixture did not run: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("credential process fixture did not write marker: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	privileged, err := s3AWSConfig(t.Context(), Config{Region: "eu-west-1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = privileged.Credentials.Retrieve(ctx)
	if err == nil {
		t.Fatal("privileged S3 unexpectedly found credentials in an untrusted profile")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("privileged S3 ran credential_process: %v", err)
	}
}

func TestS3CredentialProcessChild(t *testing.T) {
	marker := os.Getenv("SOVREL_CREDENTIAL_PROCESS_MARKER")
	if marker == "" {
		return
	}
	if err := os.WriteFile(marker, []byte("executed"), 0600); err != nil {
		os.Exit(2)
	}
	_, _ = fmt.Fprint(os.Stdout, `{"Version":1,"AccessKeyId":"from-process","SecretAccessKey":"test-secret"}`)
	os.Exit(0)
}

func TestPrivilegedS3RejectsAmbientCertificateOverride(t *testing.T) {
	clearS3TestEnvironment(t)
	t.Setenv("SSL_CERT_FILE", filepath.Join(t.TempDir(), "untrusted.pem"))
	_, err := newS3WithPrivilege(t.Context(), Config{Bucket: "test", AccessKeyID: "key", SecretAccessKey: "secret"}, true)
	if err == nil || !strings.Contains(err.Error(), "SSL_CERT_FILE") {
		t.Fatalf("privileged S3 accepted an ambient trust root: %v", err)
	}
}

func TestPrivilegedS3DoesNotReadContainerTokenFile(t *testing.T) {
	clearS3TestEnvironment(t)
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.Header.Get("Authorization"):
		default:
		}
		http.Error(w, "no credentials", http.StatusForbidden)
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "sensitive-token")
	if err := os.WriteFile(token, []byte("secret-that-must-not-be-sent"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", server.URL)
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", token)
	config, err := s3AWSConfig(t.Context(), Config{Region: "eu-west-1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, _ = config.Credentials.Retrieve(ctx)
	select {
	case authorization := <-requests:
		t.Fatalf("privileged S3 sent a container token to an ambient endpoint: %q", authorization)
	default:
	}
}

func TestServiceS3MissingRoleExplainsProfileExclusion(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	role := serviceRole{ec2rolecreds.New(func(o *ec2rolecreds.Options) {
		o.Client = imds.New(imds.Options{Endpoint: srv.URL, ClientEnableState: imds.ClientEnabled})
	})}
	_, err := role.Retrieve(t.Context())
	if err == nil || !strings.Contains(err.Error(), "ignores shared AWS profiles") {
		t.Fatalf("missing service hint: %v", err)
	}
}
