package app

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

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
