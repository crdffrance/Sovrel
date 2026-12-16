package app

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

type alertTransport func(*http.Request) (*http.Response, error)

func (f alertTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestTelegramLocalTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]string
		if r.URL.Path != "/bot1234:disposable/sendMessage" || json.NewDecoder(r.Body).Decode(&v) != nil || v["chat_id"] != "-123" {
			t.Error("wrong request")
		}
		json.NewEncoder(w).Encode(map[string]bool{"ok": v["text"] == "ready"})
	}))
	defer server.Close()
	tr := alertTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.telegram.org" {
			return nil, fmt.Errorf("wrong endpoint")
		}
		r.URL.Host = server.Listener.Addr().String()
		return server.Client().Transport.RoundTrip(r)
	})
	a := AlertSettings{TelegramToken: "1234:disposable", TelegramChat: "-123"}
	for _, v := range []string{"ready", "rejected"} {
		if e := a.send(t.Context(), "telegram", v, tr); (e == nil) != (v == "ready") {
			t.Fatal(e)
		}
	}
}

func TestSMTPAlertLocalTLS(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	smtp, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: server.TLS.Certificates, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer smtp.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ch := make(chan error, 1)
	go func() {
		conn, err := smtp.Accept()
		if err != nil {
			ch <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		ch <- smtpDialogue(conn)
	}()
	a := AlertSettings{SMTPHost: "127.0.0.1", SMTPUser: "qa", SMTPPassword: "temporary", From: "qa@example.test", To: "ops@example.test"}
	err = a.email(ctx, "test alert", smtp.Addr().String(), &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: a.SMTPHost})
	if err != nil {
		t.Fatal(err)
	}
	if err = <-ch; err != nil {
		t.Fatal(err)
	}
}
func smtpDialogue(c net.Conn) error {
	r := textproto.NewReader(bufio.NewReader(c))
	fmt.Fprint(c, "220 localhost ESMTP\r\n")
	for _, step := range [][2]string{
		{"EHLO ", "250-localhost\r\n250 AUTH PLAIN"},
		{"AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00qa\x00temporary")), "235 OK"},
		{"MAIL FROM:<qa@example.test>", "250 OK"},
		{"RCPT TO:<ops@example.test>", "250 OK"},
		{"DATA", "354 body"},
	} {
		line, e := r.ReadLine()
		if e != nil || !strings.HasPrefix(line, step[0]) {
			return fmt.Errorf("unexpected SMTP step")
		}
		io.WriteString(c, step[1]+"\r\n")
	}
	b, e := r.ReadDotBytes()
	if e != nil || !strings.Contains(string(b), "test alert") || !strings.Contains(string(b), "Subject: CRDF Sovrel") {
		return fmt.Errorf("missing email body")
	}
	_, e = io.WriteString(c, "250 saved\r\n")
	return e
}
