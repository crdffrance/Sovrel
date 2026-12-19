package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"regexp"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/space"
)

// Optional agent notifications contain only the configured host, generic
// status codes and aggregate counts. Never include a path or a raw error.
type AlertSettings struct {
	Webhook       string `yaml:"webhook,omitempty"`
	Discord       string `yaml:"discord,omitempty"`
	TelegramToken string `yaml:"telegram_token,omitempty"`
	TelegramChat  string `yaml:"telegram_chat,omitempty"`
	SMTPHost      string `yaml:"smtp_host,omitempty"`
	SMTPUser      string `yaml:"smtp_user,omitempty"`
	SMTPPassword  string `yaml:"smtp_password,omitempty"`
	From          string `yaml:"from,omitempty"`
	To            string `yaml:"to,omitempty"`
	Summary       string `yaml:"summary,omitempty"`
	MinFreeMiB    int64  `yaml:"min_free_mib,omitempty"`
}

// PlanAlertSettings is only called on explicit edit. Credentials must never
// be included in overview data or exported templates.
func PlanAlertSettings(path string) (AlertSettings, error) {
	c, e := readConfig(path)
	if e != nil || c.Alerts == nil {
		return AlertSettings{}, e
	}
	return *c.Alerts, nil
}

func SavePlanAlerts(path string, old, next AlertSettings) error {
	if next != (AlertSettings{}) {
		if err := next.validate(); err != nil {
			return err
		}
	}
	return editConfigYAML(path, func(root *yaml.Node) error {
		var current struct {
			Alerts AlertSettings `yaml:"alerts"`
		}
		if err := root.Decode(&current); err != nil {
			return err
		}
		if current.Alerts != old {
			return errors.New("alert settings changed. Close and reopen the editor")
		}
		if next == (AlertSettings{}) {
			removeConfigField(root, "alerts")
			return nil
		}
		return setControl(root, "alerts", next)
	})
}

func (a AlertSettings) validate() error {
	for _, address := range []string{a.Webhook, a.Discord} {
		if address == "" {
			continue
		}
		u, e := url.Parse(address)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return errors.New("alert endpoints require HTTPS without user information or fragments")
		}
	}
	if a.Summary != "" && a.Summary != "daily" && a.Summary != "weekly" {
		return errors.New("alerts.summary must be daily or weekly")
	}
	if a.MinFreeMiB < 0 || a.MinFreeMiB > 1<<40 {
		return errors.New("invalid min_free_mib")
	}
	if a.TelegramToken != "" || a.TelegramChat != "" {
		if !regexp.MustCompile("^[0-9]+:[A-Za-z0-9_-]+$").MatchString(a.TelegramToken) || a.TelegramChat == "" {
			return errors.New("invalid Telegram alert settings")
		}
	}
	if a.SMTPHost != "" || a.To != "" || a.From != "" || a.SMTPUser != "" || a.SMTPPassword != "" {
		if !regexp.MustCompile("^[a-zA-Z0-9.-]+$").MatchString(a.SMTPHost) || (a.SMTPUser == "") != (a.SMTPPassword == "") {
			return errors.New("check SMTP host and credentials")
		}
		for _, s := range []string{a.From, a.To} {
			address, e := mail.ParseAddress(s)
			if e != nil || address.Address != s || strings.ContainsAny(s, "\r\n") {
				return errors.New("use a single email address for each of from and to")
			}
		}
	}
	if a.Webhook == "" && a.Discord == "" && a.TelegramToken == "" && a.SMTPHost == "" {
		return errors.New("configure an alert destination or omit alerts")
	}
	return nil
}

type alertReceipt struct {
	Status      string
	Period      string
	Destination string
}

func healthCode(c Config, s daemonState, now time.Time, free func(string) (uint64, error)) string {
	var flags []string
	if s.LastError != "" {
		flags = append(flags, "backup failed")
	}
	if s.LastPartial.After(s.completion()) {
		flags = append(flags, "partial backup")
	}
	if s.Verify.LastError != "" {
		flags = append(flags, "verification failed")
	}
	if s.Prune.LastError != "" {
		flags = append(flags, "cleanup failed")
	}
	if ProtectionOverdue(now, c.BackupInterval, c.ProtectionMaxAge, s.LastComplete, s.ProtectionSince) {
		flags = append(flags, "complete backup overdue")
	}
	if c.CleanupPaused {
		flags = append(flags, "emergency hold")
	}
	if pendingAlert(c) != "" {
		flags = append(flags, "unusual changes")
	}
	if c.Alerts != nil && c.Alerts.MinFreeMiB > 0 {
		for _, p := range []string{c.CacheDir, c.Repository.LocalPath} {
			if p != "" {
				if n, e := free(p); e == nil && n>>20 < uint64(c.Alerts.MinFreeMiB) {
					flags = append(flags, "low free space")
					break
				}
			}
		}
	}
	return strings.Join(flags, ", ")
}

// Flag large spikes only after at least three other active days. Keep this
// informational: database growth or a newly included folder is often benign.
func uploadSpike(days []DaySummary, now time.Time) bool {
	var total, today int64
	n := 0
	first, last := now.AddDate(0, 0, -14).Format(time.DateOnly), now.Format(time.DateOnly)
	for _, day := range days {
		if day.Date == last {
			today = day.Uploaded
		}
		if day.Date >= first && day.Date < last && day.Points > 0 {
			total += day.Uploaded
			n++
		}
	}
	return n >= 3 && today >= 100<<20 && today/3 > total/int64(n)
}

func alertMessage(c Config, now time.Time, days []DaySummary, status string, old alertReceipt) (string, alertReceipt) {
	next := old
	next.Status = status
	text := ""
	if old.Status != status {
		text = status
		if status == "" {
			text = "back to normal"
		}
	}
	if c.Alerts.Summary != "" {
		n := 1
		next.Period = now.Format(time.DateOnly)
		if c.Alerts.Summary == "weekly" {
			year, week := now.ISOWeek()
			next.Period = fmt.Sprintf("%d-W%02d", year, week)
			n = 7
		}
		if next.Period != old.Period {
			first, last := now.AddDate(0, 0, -n).Format(time.DateOnly), now.Format(time.DateOnly)
			var points, partial int
			var uploaded int64
			for _, d := range days {
				if d.Date >= first && d.Date < last {
					points += d.Points
					partial += d.Partial
					uploaded += d.Uploaded
				}
			}
			text = fmt.Sprintf("%s report for %s through %s. %d complete points, %d partial, %d MiB uploaded.", c.Alerts.Summary, first, now.AddDate(0, 0, -1).Format(time.DateOnly), points-partial, partial, uploaded>>20) + " " + text
			if old.Status == status && status != "" {
				text += status
			}
		}
	}
	if text == "" {
		return "", next
	}
	return "CRDF Sovrel · " + c.Host + " · " + strings.TrimSpace(text), next
}

func checkReports(ctx context.Context, c Config, s daemonState, now time.Time, log *runLog) {
	a := c.Alerts
	var receipts map[string]alertReceipt
	var days []DaySummary
	if readSummary(c, "alert-receipts", &receipts) != nil || readSummary(c, "protection-days", &days) != nil {
		log.warn("Could not read local alert history.")
		return
	}
	if receipts == nil {
		receipts = map[string]alertReceipt{}
	}
	status := healthCode(c, s, now, space.Available)
	if uploadSpike(days, now) {
		if status != "" {
			status += ", "
		}
		status += "unusually high upload volume"
	}
	changed := false
	budget, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, target := range []struct{ name, address string }{{"webhook", a.Webhook}, {"discord", a.Discord}, {"telegram", a.TelegramToken}, {"email", a.SMTPHost}} {
		if target.address == "" {
			continue
		}
		recipient := ""
		switch target.name {
		case "telegram":
			recipient = a.TelegramChat
		case "email":
			recipient = a.To
		}
		destination := fmt.Sprintf("%x", sha256.Sum256([]byte(target.address+"\x00"+recipient)))
		previous := receipts[target.name]
		if previous.Destination != destination {
			previous = alertReceipt{Destination: destination}
		}
		message, next := alertMessage(c, now, days, status, previous)
		if message == "" {
			continue
		}
		child, stop := context.WithTimeout(budget, 3*time.Second)
		err := a.deliver(child, target.name, message)
		stop()
		if err != nil {
			log.warn("Could not deliver %s notification. Check network and alert settings.", target.name)
			continue
		}
		receipts[target.name] = next
		changed = true
	}
	if changed && writeSummary(c, "alert-receipts", receipts) != nil {
		log.warn("Could not persist alert delivery state.")
	}
}

func (a AlertSettings) deliver(ctx context.Context, kind, message string) error {
	return a.send(ctx, kind, message, nil)
}

func (a AlertSettings) send(ctx context.Context, kind, message string, transport http.RoundTripper) error {
	address := a.Webhook
	body := map[string]any{"text": message}
	switch kind {
	case "discord":
		address = a.Discord
		body = map[string]any{"content": message, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "telegram":
		address = "https://api.telegram.org/bot" + a.TelegramToken + "/sendMessage"
		body["chat_id"] = a.TelegramChat
	case "email":
		return a.email(ctx, message, net.JoinHostPort(a.SMTPHost, "465"), &tls.Config{ServerName: a.SMTPHost, MinVersion: tls.VersionTLS12})
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("notification rejected")
	}
	if kind == "telegram" {
		var reply struct {
			OK bool `json:"ok"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&reply) != nil || !reply.OK {
			return errors.New("Telegram did not acknowledge the notification")
		}
	}
	return nil
}
func (a AlertSettings) email(ctx context.Context, message, address string, config *tls.Config) error {
	dial := tls.Dialer{Config: config}
	conn, err := dial.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if d, ok := ctx.Deadline(); ok {
		if err = conn.SetDeadline(d); err != nil {
			return err
		}
	}
	client, err := smtp.NewClient(conn, a.SMTPHost)
	if err != nil {
		return err
	}
	defer client.Close()
	if a.SMTPUser != "" {
		if err = client.Auth(smtp.PlainAuth("", a.SMTPUser, a.SMTPPassword, a.SMTPHost)); err != nil {
			return err
		}
	}
	if err = client.Mail(a.From); err != nil {
		return err
	}
	if err = client.Rcpt(a.To); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: CRDF Sovrel\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", a.From, a.To, message); err != nil {
		return err
	}
	return w.Close()
}
