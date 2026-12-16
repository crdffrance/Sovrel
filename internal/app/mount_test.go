package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/store"
)

func testReadOnlyVolume(t *testing.T, h DesktopHistory, id string) {
	t.Helper()
	ctx := t.Context()
	s, v, _, closeStore, err := h.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	vol, err := maint.OpenVolume(ctx, s, v, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = vol.OpenFile(ctx, "/docs/n1", os.O_CREATE, 0600); err == nil {
		t.Fatal("created")
	}
	if _, err = vol.Stat(ctx, "/docs/../n1"); err == nil {
		t.Fatal("escaped")
	}
	const host = "127.0.0.1:29999"
	const token = "test-token"
	handler := volumeHandler(vol, host, token)
	for _, tc := range []struct {
		method, auth, name, body string
		status                   int
	}{
		{"GET", "", "docs/n1", "", 401},
		{"PUT", token, "docs/n1", "", 405},
		{"DELETE", token, "docs/n1", "", 405},
		{"HEAD", token, "docs/n1", "", 200},
		{"PROPFIND", token, "docs/", "n1", 207},
		{"GET", token, "docs/n1", "port", 206},
	} {
		req := httptest.NewRequest(tc.method, "http://"+host+"/"+tc.name, nil)
		req.Header.Set("Authorization", "Bearer "+tc.auth)
		if tc.method == "GET" {
			req.Header.Set("Range", "bytes=2-5")
		}
		req.Header.Set("Depth", "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.body) {
			t.Fatalf("%s: %d %q", tc.method, response.Code, response.Body.String()[:min(120, response.Body.Len())])
		}
	}
	if os.Getenv("SOVREL_TEST_MOUNT") == "1" {
		testNativeVolume(t, h, id)
	}
	if os.Getenv("SOVREL_TEST_RCLONE") != "1" {
		return
	}
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = volumeHandler(vol, server.Listener.Addr().String(), token)
	server.Start()
	defer server.Close()
	cmd, e := store.MountCommand(ctx, server.URL, token, "unused")
	if e != nil {
		t.Fatal(e)
	}
	cmd.Args = []string{cmd.Path, "cat", "sovrel:docs/n1", "--config", os.DevNull, "--retries", "1", "--low-level-retries", "1"}
	output, err := cmd.CombinedOutput()
	if err != nil || !bytes.Equal(output, []byte("important")) {
		t.Fatalf("volume transport: %v %q", err, string(output[:min(250, len(output))]))
	}
	f, err := vol.OpenFile(ctx, "docs/n1", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Seek(-4, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	b, e := io.ReadAll(f)
	if e != nil || string(b) != "tant" {
		t.Fatal(e, string(b))
	}
}

func testNativeVolume(t *testing.T, h DesktopHistory, id string) {
	t.Helper()
	t.Log("Checking native read-only mount from the second copy")
	dir := t.TempDir()
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	target := make(chan string, 1)
	finished := make(chan error, 1)
	go func() { finished <- h.Mount(ctx, id, dir, func(p string) { target <- p }) }()
	var path string
	select {
	case path = <-target:
	case err := <-finished:
		t.Fatalf("mount preparation failed: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			b, e := os.ReadFile(filepath.Join(path, "docs", "n1"))
			if e != nil {
				continue
			}
			if string(b) != "important" {
				t.Error("wrong content")
			}
			if err := os.WriteFile(filepath.Join(path, "docs", "write-rejected"), []byte("fail"), 0600); err == nil {
				t.Error("volume accepted write")
			}
			stop()
			select {
			case err := <-finished:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("detach: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("detach timeout")
			}
			for range 30 {
				if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
					return
				}
				time.Sleep(time.Second / 10)
			}
			t.Fatal("mount point left behind")
		case e := <-finished:
			t.Fatalf("early mount exit: %v", e)
		case <-ctx.Done():
			t.Fatal("volume did not become readable")
		}
	}
}
