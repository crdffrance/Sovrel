//go:build darwin || windows

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestSMBBackupRestoreIntegration(t *testing.T) {
	share := os.Getenv("SOVREL_TEST_SMB_SHARE")
	if share == "" {
		t.Skip("set SOVREL_TEST_SMB_SHARE for a disposable share")
	}
	port, err := strconv.Atoi(os.Getenv("SOVREL_TEST_SMB_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("Sovrel SMB integration round trip\n")
	if err := os.WriteFile(filepath.Join(source, "file.txt"), want, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private.json")
	public := filepath.Join(root, "public.json")
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("SMB integration test secret phrase of sufficient length\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.yaml")
	config := Config{Host: "smb-test", Repository: store.Config{Prefix: fmt.Sprintf("sovrel-test-%d", time.Now().UnixNano()), SMB: &store.SMBConfig{Share: share, Username: os.Getenv("SOVREL_TEST_SMB_USER"), Password: os.Getenv("SOVREL_TEST_SMB_PASSWORD"), Port: port}}, CacheDir: filepath.Join(root, "cache"), LocalVault: filepath.Join(root, "vault.json"), SecretFile: secret, SecretMode: "phrase", PublicKey: public, Encryption: "aes-256-gcm", RetentionDays: 30, Jobs: []model.Job{{Path: source}}}
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configPath, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, command := range [][]string{{"init"}, {"backup", "--all"}, {"verify", "--full", "--restore-test"}, {"restore", "latest", "--to", filepath.Join(root, "restored")}} {
		var out, log bytes.Buffer
		args := append([]string{"--config", configPath}, command...)
		if err := Run(ctx, args, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", command, err, out.String(), log.String())
		}
	}
	restored, err := os.ReadFile(filepath.Join(root, "restored", "source", "file.txt"))
	if err != nil || sha256.Sum256(restored) != sha256.Sum256(want) {
		t.Fatalf("restored file: %q, %v", restored, err)
	}
	if err := ReconnectDesktopDestination(ctx, configPath, DesktopDestinationCredentials{Kind: "smb", Username: config.Repository.SMB.Username, Password: config.Repository.SMB.Password, Domain: config.Repository.SMB.Domain}); err != nil {
		t.Fatalf("reconnect original SMB repository: %v", err)
	}
	checkSMBLockReleaseAfterDisconnect(t, config)
	checkSMBBackupReconnect(t, config, configPath, source)
}

func checkSMBBackupReconnect(t *testing.T, config Config, configPath, source string) {
	t.Helper()
	settings, folder, err := config.Repository.SMB.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	host, share, _ := strings.Cut(strings.TrimPrefix(settings.Share, "//"), "/")
	if settings.Port == 0 {
		settings.Port = 445
	}
	upstream := net.JoinHostPort(host, strconv.Itoa(settings.Port))
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 8)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- client
			go func() {
				defer client.Close()
				server, err := net.DialTimeout("tcp", upstream, 5*time.Second)
				if err != nil {
					return
				}
				defer server.Close()
				done := make(chan struct{})
				go func() {
					_, _ = io.Copy(server, client)
					_ = server.Close()
					close(done)
				}()
				_, _ = io.Copy(client, server)
				_ = client.Close()
				<-done
			}()
		}
	}()
	settings.Port = listener.Addr().(*net.TCPAddr).Port
	settings.Share = "//127.0.0.1/" + share
	if folder != "" {
		settings.Share += "/" + folder
	}
	config.Repository.SMB = &settings
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	want := []byte("Updated after a lost SMB connection\n")
	if err := os.WriteFile(filepath.Join(source, "file.txt"), want, 0600); err != nil {
		t.Fatal(err)
	}
	dropped := false
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ctx = WithOperationProgress(ctx, func(p OperationProgress) {
		if p.Phase == PhaseBackup && !dropped {
			dropped = true
			select {
			case client := <-accepted:
				_ = client.Close()
			case <-ctx.Done():
				t.Error("did not observe the initial SMB session")
			}
		}
	})
	var out, log bytes.Buffer
	if err := Run(ctx, []string{"--config", configPath, "backup", "--all"}, &out, &log); err != nil {
		t.Fatalf("backup after SMB disconnect: %v\n%s\n%s", err, out.String(), log.String())
	}
	if !dropped || !strings.Contains(log.String(), "Reconnecting and retrying") {
		t.Fatalf("SMB loss did not exercise the retry: %s", log.String())
	}
	for _, args := range [][]string{{"verify", "--full", "--restore-drill"}, {"restore", "latest", "--to", filepath.Join(filepath.Dir(source), "reconnected")}} {
		if err := Run(ctx, append([]string{"--config", configPath}, args...), io.Discard, io.Discard); err != nil {
			t.Fatalf("%v after SMB reconnect: %v", args, err)
		}
	}
	restored, err := os.ReadFile(filepath.Join(filepath.Dir(source), "reconnected", "source", "file.txt"))
	if err != nil || sha256.Sum256(restored) != sha256.Sum256(want) {
		t.Fatalf("restored after SMB reconnect: %q, %v", restored, err)
	}
}

func checkSMBLockReleaseAfterDisconnect(t *testing.T, config Config) {
	t.Helper()
	ctx := t.Context()
	repo, err := store.OpenExisting(ctx, config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	closer := repo.(io.Closer)
	t.Cleanup(func() { _ = closer.Close() })
	v, err := vault.Load(config.LocalVault, config.SecretFile)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(ctx, repo, v, config.Host, "backup", config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.release(); err != nil {
		t.Fatalf("release after disconnect: %v", err)
	}
	fresh, err := store.OpenExisting(ctx, config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.(io.Closer).Close() })
	owner, _, err := readLock(ctx, fresh, v)
	if err != nil || owner.Token != "" {
		t.Fatalf("expected the recovered repository lock to be free: %v", err)
	}
}
