package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentReportsAndQuietHours(t *testing.T) {
	for _, bad := range []AlertSettings{{Webhook: "http://example.org"}, {Discord: "https://abc:xyz@example.org/"}, {TelegramToken: "x"}, {SMTPHost: "mail", From: "a@b", To: "b@a\r\nBcc: extra@b"}, {Webhook: "https://example.org", Summary: "tomorrow"}} {
		if bad.validate() == nil {
			t.Errorf("accepted invalid alert settings")
		}
	}
	now := time.Date(2026, 12, 15, 23, 0, 0, 0, time.Local)
	c := Config{CacheDir: t.TempDir(), Host: "qa", BackupInterval: "off", Alerts: &AlertSettings{Webhook: "https://example.org/secret", Summary: "daily", MinFreeMiB: 200}}
	if err := c.Alerts.validate(); err != nil {
		t.Fatal(err)
	}
	var state daemonState
	state.LastError = "sensitive filename"
	status := healthCode(c, state, now, func(string) (uint64, error) { return 1, nil })
	if !strings.Contains(status, "low free space") || !strings.Contains(status, "backup failed") {
		t.Fatal(status)
	}
	days := []DaySummary{{Date: "2026-12-12", Points: 1}, {Date: "2026-12-13", Points: 1}, {Date: "2026-12-14", Points: 3, Partial: 1, Uploaded: 10 << 20}, {Date: "2026-12-15", Points: 1, Uploaded: 200 << 20}}
	if !uploadSpike(days, now) || uploadSpike(days[1:], now) {
		t.Fatal("bad spike detection")
	}
	text, receipt := alertMessage(c, now, days, status, alertReceipt{})
	if !strings.Contains(text, "2 complete points, 1 partial, 10 MiB") || strings.Contains(text, "sensitive") || strings.Contains(text, "secret") {
		t.Fatal(text)
	}
	if msg, _ := alertMessage(c, now, days, status, receipt); msg != "" {
		t.Fatal(msg)
	}
	if msg, _ := alertMessage(c, now, days, "", receipt); !strings.Contains(msg, "back to normal") {
		t.Fatal(msg)
	}
	c.Alerts.Summary = "weekly"
	if msg, _ := alertMessage(c, now, days, status, receipt); !strings.Contains(msg, "4 complete points") {
		t.Fatal(msg)
	}
	for _, bad := range []string{"12:00-12:00", "00:00-24:00", "12:00", "6:00-14:00"} {
		if _, e := parseRateHours(bad); e == nil {
			t.Fatal(bad)
		}
	}
	h, e := parseRateHours("23:00-06:00")
	if e != nil || !h.active(now) || !h.active(now.Add(time.Hour)) || h.active(now.Add(7*time.Hour)) || h.active(now.Add(-time.Minute)) {
		t.Fatal(h, e)
	}
}

func TestAlertDeliveryLocalTLS(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || !strings.Contains(string(data), "example") || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong request")
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "/reject":
			w.WriteHeader(http.StatusBadRequest)
		case "/discord":
			if !strings.Contains(string(data), "allowed_mentions") {
				t.Error("unexpected Discord permissions")
			}
			w.WriteHeader(http.StatusNoContent)
		case "/ok":
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Error("followed redirect or unexpected URL")
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		path string
		good bool
	}{{"/ok", true}, {"/redirect", false}, {"/reject", false}, {"/discord", true}} {
		a := AlertSettings{Webhook: server.URL + tc.path, Discord: server.URL + tc.path}
		kind := "webhook"
		if tc.path == "/discord" {
			kind = "discord"
		}
		if err := a.send(t.Context(), kind, "example", server.Client().Transport); (err == nil) != tc.good {
			t.Fatal(tc.path, err)
		}
	}
	if count.Load() != 4 {
		t.Fatal("unexpected request count")
	}
}
