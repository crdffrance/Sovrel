package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/net/webdav"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/privatefile"
)

func volumeHandler(vol *maint.Volume, host, token string) http.Handler {
	h := &webdav.Handler{FileSystem: vol, LockSystem: webdav.NewMemLS()}
	slots := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 && !nativeVolumeAuth(w, r, token) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case "OPTIONS":
			w.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
			w.Header().Set("DAV", "1")
			w.WriteHeader(200)
			return
		case "GET", "HEAD":
		case "PROPFIND":
			if depth := r.Header.Get("Depth"); depth != "1" && depth != "0" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		h.ServeHTTP(w, r)
	})
}

// A fresh, loopback-only read adapter lives exactly as long as the mount
// helper. There is no HTTP management interface and no repository write API.
func (h DesktopHistory) Mount(ctx context.Context, id, dir string, starting func(string)) error {
	if !filepath.IsAbs(dir) {
		return errors.New("choose an absolute parent folder")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if err = privatefile.CheckRootPathForWrite(resolved); err != nil {
		return err
	}
	if h.Recovery == nil {
		c, e := readConfig(h.ConfigPath)
		if e != nil {
			return e
		}
		if e = validateRootOperationState(c); e != nil {
			return e
		}
		for _, job := range c.Jobs {
			for _, root := range job.Roots {
				if desktopPathInside(resolved, root.Path) {
					return errors.New("choose a mount point outside backup sources")
				}
			}
		}
		for _, d := range c.options(h.ConfigPath).ExcludePaths {
			if desktopPathInside(resolved, d) {
				return errors.New("choose a mount point outside backup storage and protected folders")
			}
		}
	}
	h.readOnly = true
	s, v, c, closeStore, err := h.open(ctx)
	if err != nil {
		return err
	}
	defer closeStore()
	if c.Repository.LocalPath != "" && desktopPathInside(resolved, c.Repository.LocalPath) {
		return errors.New("mount outside the repository")
	}
	vol, err := maint.OpenVolume(ctx, s, v, id)
	if err != nil {
		return err
	}
	target, e := os.MkdirTemp(resolved, "Sovrel-")
	if e != nil {
		return e
	}
	// WinFsp creates a new mount directory. Unix FUSE expects an empty one.
	if runtime.GOOS == "windows" {
		if e = os.Remove(target); e != nil {
			return e
		}
	} else {
		defer os.Remove(target)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	token := rand.Text()
	addr := listener.Addr().String()
	client, stop := context.WithCancel(ctx)
	defer stop()
	if nativeMount {
		parent := target
		target = filepath.Join(parent, "Sovrel")
		if err = os.Mkdir(target, 0700); err != nil {
			return err
		}
		defer os.Remove(target)
	}
	server := &http.Server{Handler: volumeHandler(vol, addr, token), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return client }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener); stop() }()
	if starting != nil {
		starting(target)
	}
	err = runVolume(client, "http://"+addr+"/", token, target)
	stop()
	finish, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if server.Shutdown(finish) != nil {
		server.Close()
	}
	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("mount failed: %w", err)
	}
	return ctx.Err()
}
