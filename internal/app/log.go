package app

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// runLog keeps operational messages on stderr, away from JSON on stdout.
type runLog struct {
	mu       sync.Mutex // serializes journal lines and the terminal progress display
	out      io.Writer
	colors   terminalColors
	start    time.Time
	debug    bool
	secrets  []string
	progress *backupProgress
	feed     *cliFeed
}

func newRunLog(out io.Writer) *runLog {
	enabled := strings.EqualFold(os.Getenv("SOVREL_LOG_LEVEL"), "debug")
	switch strings.ToLower(os.Getenv("SOVREL_DEBUG")) {
	case "1", "true", "yes", "on":
		enabled = true
	}
	return &runLog{out: out, colors: modeFor(out).colors, start: time.Now(), debug: enabled}
}

func (l *runLog) protect(c Config) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.secrets = []string{c.Repository.AccessKeyID, c.Repository.SecretAccessKey, c.Repository.SessionToken}
	if a := c.Alerts; a != nil {
		l.secrets = append(l.secrets, a.Webhook, a.Discord, a.TelegramToken, a.SMTPPassword)
	}
	if c.Repository.SMB != nil {
		l.secrets = append(l.secrets, c.Repository.SMB.Password)
	}
	if c.Replica != nil {
		l.secrets = append(l.secrets, c.Replica.AccessKeyID, c.Replica.SecretAccessKey, c.Replica.SessionToken)
		if c.Replica.SMB != nil {
			l.secrets = append(l.secrets, c.Replica.SMB.Password)
		}
	}
}

func (l *runLog) redact(message string) string {
	for _, secret := range l.secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
	}
	return message
}

func (l *runLog) write(level, style, format string, args ...any) {
	if level == "DEBU" && !l.debug {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writeLocked(level, style, format, args...)
}

func (l *runLog) writeLocked(level, style, format string, args ...any) {
	l.feed.capture(level, format, args...)
	message := l.redact(fmt.Sprintf(format, args...))
	message = strings.ReplaceAll(message, "\r", "\\r")
	message = strings.ReplaceAll(message, "\x1b", "\\x1b")
	if l.progress != nil && l.progress.lineActive {
		fmt.Fprint(l.out, "\r\033[2K")
		l.progress.lineActive = false
	}
	prefix := l.colors.paint(style, fmt.Sprintf("%s[%04d]", level, int(time.Since(l.start).Seconds())))
	for _, line := range strings.Split(strings.TrimSuffix(message, "\n"), "\n") {
		fmt.Fprintf(l.out, "%s %s\n", prefix, line)
	}
}

func (l *runLog) success(format string, args ...any) { l.write("INFO", green, format, args...) }
func (l *runLog) info(format string, args ...any)    { l.write("INFO", cyan, format, args...) }
func (l *runLog) debugf(format string, args ...any)  { l.write("DEBU", magenta, format, args...) }
func (l *runLog) warn(format string, args ...any)    { l.write("WARN", yellow, format, args...) }
func (l *runLog) errorf(format string, args ...any)  { l.write("ERRO", red, format, args...) }
