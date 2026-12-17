package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type setupLayout struct {
	plan        bool
	planName    string
	protected   []string
	admin       string
	config      string
	credentials string
	vault       string
	secret      string
	public      string
	cache       string
	kit         string
	localRepo   string
	user        string
	bin         string
	task        string
}

func setupProtectedPaths(layout setupLayout) []string {
	paths := make([]string, 0, 3+len(layout.protected))
	seen := make(map[string]bool)
	for _, path := range append([]string{layout.admin, layout.kit, filepath.Dir(layout.vault)}, layout.protected...) {
		path = filepath.Clean(path)
		if path != "." && !seen[path] {
			paths = append(paths, path)
			seen[path] = true
		}
	}
	return paths
}

const (
	macDesktopAdmin  = "/Library/Application Support/Sovrel"
	macSystemAdmin   = "/private/var/root/Sovrel"
	macDesktopConfig = macDesktopAdmin + "/config.yaml"
	macSystemConfig  = macSystemAdmin + "/config.yaml"
	macProtectedRoot = "/Library/Application Support/Sovrel-System"
	macProtectedCLI  = macProtectedRoot + "/bin/sovrel"
	macProtectedGUI  = macProtectedRoot + "/Sovrel.app/Contents/MacOS/Sovrel"
)

func macSetupLayout(executable, home string, system bool) setupLayout {
	admin, kit := macDesktopAdmin, filepath.Join(home, "Sovrel-Recovery-Kit")
	if system {
		admin, kit = macSystemAdmin, "/private/var/root/Sovrel-Recovery-Kit"
		// Root setup launches child CLI commands. Never execute the optional
		// presentation link in /usr/local, which Homebrew may let a user replace.
		executable = macProtectedCLI
	}
	return setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"),
		vault: filepath.Join(admin, "vault.json"), secret: filepath.Join(admin, "secret"),
		public: filepath.Join(admin, "recovery-public.json"), cache: filepath.Join(admin, "cache"),
		kit: kit, localRepo: filepath.Join(admin, "repository"), bin: executable,
	}
}

func installedSetupLayout() (setupLayout, error) {
	executable, err := os.Executable()
	if err != nil {
		return setupLayout{}, err
	}
	if runtime.GOOS == "windows" {
		base, err := windowsProgramDataPath()
		if err != nil {
			return setupLayout{}, err
		}
		admin := filepath.Join(base, "Sovrel")
		kit := filepath.Join(base, "Sovrel-Recovery-Kit")
		return setupLayout{
			admin: admin, config: filepath.Join(admin, "config.yaml"),
			vault: filepath.Join(admin, "vault.json"), secret: filepath.Join(admin, "secret"),
			public: filepath.Join(admin, "recovery-public.json"), cache: filepath.Join(admin, "cache"),
			kit: kit, localRepo: filepath.Join(admin, "repository"), bin: executable,
		}, nil
	}
	if runtime.GOOS == "darwin" {
		system := os.Geteuid() == 0 && (executable == macProtectedCLI || executable == "/usr/local/bin/sovrel")
		if system {
			return macSetupLayout(executable, "", true), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return setupLayout{}, err
		}
		return macSetupLayout(executable, home, false), nil
	}
	if runtime.GOOS == "linux" && filepath.Base(executable) == "sovrel-gui" {
		home, err := os.UserHomeDir()
		if err != nil {
			return setupLayout{}, err
		}
		admin := filepath.Join(home, ".local", "share", "sovrel")
		kit := filepath.Join(home, "Sovrel-Recovery-Kit")
		return setupLayout{
			admin: admin, config: filepath.Join(admin, "config.yaml"),
			vault: filepath.Join(admin, "vault.json"), secret: filepath.Join(admin, "secret"),
			public: filepath.Join(admin, "recovery-public.json"), cache: filepath.Join(admin, "cache"),
			kit: kit, localRepo: filepath.Join(admin, "repository"), bin: executable,
		}, nil
	}
	switch executable {
	case "/usr/local/bin/sovrel":
		if os.Geteuid() != 0 {
			return setupLayout{}, errors.New("run setup as root: sudo sovrel setup")
		}
		// Retain the selected account for legacy service installations.
		owner := "root"
		if unit, err := os.ReadFile("/etc/systemd/system/sovrel-daemon.service"); err == nil && strings.Contains(string(unit), "\nUser=sovrel\n") {
			owner = "sovrel"
		}
		return setupLayout{
			admin: "/etc/sovrel", config: "/etc/sovrel/config.yaml",
			credentials: "/etc/sovrel/aws-credentials", vault: "/var/lib/sovrel/vault.json",
			secret: "/etc/sovrel/secret", public: "/etc/sovrel/recovery-public.json",
			cache: "/var/lib/sovrel/cache", kit: "/root/sovrel-recovery-kit",
			localRepo: "/var/lib/sovrel/repository", user: owner, bin: executable,
		}, nil
	case "/volume1/sovrel-admin/bin/sovrel":
		admin := "/volume1/sovrel-admin"
		return setupLayout{
			admin: admin, config: admin + "/config.yaml", credentials: admin + "/aws-credentials",
			vault: admin + "/vault.json", secret: admin + "/secret",
			public: admin + "/recovery-public.json", cache: admin + "/cache",
			kit: admin + "/recovery-kit", localRepo: "/volume1/sovrel-repository",
			bin: executable, task: admin + "/backup-task.sh",
		}, nil
	default:
		return setupLayout{}, errors.New("install Sovrel before running setup")
	}
}

type setupPrompt struct {
	in          *bufio.Reader
	out         io.Writer
	hideSecrets bool
}

var errInputExhausted = errors.New("setup needs an interactive terminal or complete input")

// Remove the terminal's line ending only. Spaces can be part of a phrase
// or a share password and must match what the desktop wizard stores.
func setupInputLine(line string) string {
	if strings.HasSuffix(line, "\n") {
		return strings.TrimSuffix(line[:len(line)-1], "\r")
	}
	return line
}

func (p setupPrompt) ask(label, defaultValue string) (string, error) {
	if defaultValue == "" {
		fmt.Fprintf(p.out, "%s: ", label)
	} else {
		fmt.Fprintf(p.out, "%s [%s]: ", label, defaultValue)
	}
	line, err := p.in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", errInputExhausted
	}
	line = setupInputLine(line)
	if len(line) > 4096 || strings.ContainsAny(line, "\x00\r") {
		return "", errors.New("setup answer is too long or contains control characters")
	}
	value := strings.TrimSpace(line)
	if value == "" {
		return defaultValue, nil
	}
	return value, nil
}

func (p setupPrompt) yes(label string) (bool, error) {
	for {
		answer, err := p.ask(label+" [y/N]", "")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "", "n", "no":
			return false, nil
		case "y", "yes":
			return true, nil
		default:
			fmt.Fprintln(p.out, "Enter y or n.")
		}
	}
}

func (p setupPrompt) secret(label string) (string, error) {
	if p.hideSecrets {
		restore, err := hideEcho()
		if err != nil {
			return "", fmt.Errorf("hide credential input: %w", err)
		}
		defer restore()
	}
	fmt.Fprintf(p.out, "%s: ", label)
	line, err := p.in.ReadString('\n')
	if p.hideSecrets {
		fmt.Fprintln(p.out)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", errInputExhausted
	}
	line = setupInputLine(line)
	if len(line) > 4096 || strings.ContainsAny(line, "\x00\r") {
		return "", errors.New("credential is too long or contains control characters")
	}
	return line, nil
}

func (p setupPrompt) passphrase() ([]byte, error) {
	first, err := p.secret("Repository secret phrase (24+ characters, hidden)")
	if err != nil {
		return nil, err
	}
	if err := vault.ValidatePassphrase([]byte(first)); err != nil {
		return nil, err
	}
	second, err := p.secret("Confirm repository secret phrase (hidden)")
	if err != nil {
		return nil, err
	}
	if first != second {
		return nil, errors.New("passphrases do not match")
	}
	return []byte(first), nil
}

func setupIdentity(layout setupLayout) (uid, gid int, err error) {
	if layout.user == "" {
		return os.Geteuid(), os.Getegid(), nil
	}
	account, err := user.Lookup(layout.user)
	if err != nil {
		return 0, 0, err
	}
	uid, err = strconv.Atoi(account.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(account.Gid)
	return uid, gid, err
}

func writeSetupFile(path string, content []byte, mode os.FileMode, uid, gid int) error {
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(path)); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular file %s", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".sovrel-setup-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(content); err != nil {
		file.Close()
		return err
	}
	if err = privatefile.RestrictOpen(file, mode); err != nil {
		file.Close()
		return err
	}
	if uid != os.Geteuid() || gid != os.Getegid() {
		if err = file.Chown(uid, gid); err != nil {
			file.Close()
			return err
		}
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return durable.SyncDirectory(dir)
}

func checkRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file: %s", path)
	}
	return nil
}

func initCommand(ctx context.Context, layout setupLayout) *exec.Cmd {
	args := []string{"--config", layout.config, "init"}
	var command *exec.Cmd
	if layout.user != "" && layout.user != "root" {
		command = exec.CommandContext(ctx, "/usr/sbin/runuser", append([]string{"-u", layout.user, "--", layout.bin}, args...)...)
	} else {
		command = exec.CommandContext(ctx, layout.bin, args...)
	}
	command.Env = os.Environ()
	if _, err := os.Stat(layout.credentials); err == nil {
		command.Env = append(command.Env, "AWS_SHARED_CREDENTIALS_FILE="+layout.credentials)
	}
	return command
}

func saveFingerprint(layout setupLayout, output string) error {
	const marker = "repository fingerprint: "
	var fingerprint string
	found := false
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, marker) {
			continue
		}
		if found {
			return errors.New("repository initialization reported more than one fingerprint")
		}
		found = true
		fingerprint = strings.TrimSpace(strings.TrimPrefix(line, marker))
	}
	if !found {
		return errors.New("repository initialized but did not report its fingerprint")
	}
	if len(fingerprint) != 64 {
		return errors.New("repository initialized but reported an invalid fingerprint")
	}
	if _, err := hex.DecodeString(fingerprint); err != nil {
		return errors.New("repository initialized but reported an invalid fingerprint")
	}
	if err := checkRegular(filepath.Join(layout.kit, "private.json")); err != nil {
		return nil // An externally supplied recovery identity has its own kit.
	}
	kitPublic, err := os.ReadFile(filepath.Join(layout.kit, "public.json"))
	if err != nil {
		return err
	}
	installedPublic, err := os.ReadFile(layout.public)
	if err != nil {
		return err
	}
	if string(kitPublic) != string(installedPublic) {
		return errors.New("recovery kit does not match the installed public key")
	}
	path := filepath.Join(layout.kit, "fingerprint.txt")
	if existing, err := os.ReadFile(path); err == nil {
		if strings.TrimSpace(string(existing)) != fingerprint {
			return errors.New("recovery kit contains a different fingerprint")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := fmt.Fprintln(file, fingerprint)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func runSetup(ctx context.Context, input io.Reader, out io.Writer, configPath string) error {
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if layout.admin == macSystemAdmin && filepath.Clean(configPath) != macSystemConfig {
		return errors.New("run desktop setup as the desktop account, or use sudo sovrel setup for the system profile")
	}
	layout.config = configPath
	return runSetupWithLayout(ctx, input, out, layout)
}

func runSetupWithLayout(ctx context.Context, input io.Reader, out io.Writer, layout setupLayout) error {
	if layout.admin == macSystemAdmin {
		if err := prepareLocalIdentity(layout); err != nil {
			return err
		}
		if _, err := os.Lstat(layout.secret); errors.Is(err, os.ErrNotExist) {
			if _, err := os.Lstat(layout.vault); !errors.Is(err, os.ErrNotExist) {
				return errors.New("existing system vault requires its original secret or recovery kit")
			}
			secret := make([]byte, 32)
			defer clear(secret)
			if _, err := rand.Read(secret); err != nil {
				return err
			}
			if err := writeSetupFile(layout.secret, secret, 0600, 0, 0); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return runSetupMode(ctx, input, out, layout, false)
}

func runRecover(ctx context.Context, input io.Reader, out io.Writer, configPath, kitPath string) error {
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if layout.admin == macSystemAdmin && filepath.Clean(configPath) != macSystemConfig {
		return errors.New("run desktop setup as the desktop account, or use sudo sovrel setup for the system profile")
	}
	layout.config = configPath
	if kitPath != "" {
		if !filepath.IsAbs(kitPath) {
			return errors.New("recovery kit path must be absolute")
		}
		layout.kit = filepath.Clean(kitPath)
	}
	return runSetupMode(ctx, input, out, layout, true)
}

func runSetupMode(ctx context.Context, input io.Reader, out io.Writer, layout setupLayout, recoverExisting bool) error {
	if recoverExisting {
		for _, path := range []string{layout.vault, filepath.Join(layout.kit, "private.json"), filepath.Join(layout.kit, "public.json"), filepath.Join(layout.kit, "fingerprint.txt")} {
			if err := checkRegular(path); err != nil {
				return fmt.Errorf("recovery kit or existing vault is incomplete: %w", err)
			}
		}
		if err := vault.CheckPublicKey(layout.vault, filepath.Join(layout.kit, "public.json")); err != nil {
			return err
		}
	} else {
		required := []string{layout.public}
		if !layout.plan {
			required = append(required, layout.secret)
		}
		for _, path := range required {
			if err := checkRegular(path); err != nil {
				return fmt.Errorf("installation is incomplete: %w", err)
			}
		}
		if !layout.plan {
			if info, err := os.Stat(layout.secret); err != nil || privatefile.Check(layout.secret, info) != nil {
				return errors.New("setup requires a private installed secret file")
			}
		}
		if _, err := os.Lstat(layout.vault); err == nil {
			return errors.New("repository is already initialized; use setup --recover only when restoring lost local files")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	prompt := setupPrompt{in: bufio.NewReader(input), out: out}
	if file, ok := input.(*os.File); ok && file.Fd() == os.Stdin.Fd() {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			prompt.hideSecrets = true
		}
	}
	if info, err := os.Lstat(layout.config); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("configuration must be a regular file")
		}
		current, readErr := readConfig(layout.config)
		if readErr != nil || current.Repository.LocalPath != "" || (current.Repository.Bucket != "" && current.Repository.Bucket != "change-me") {
			proceed, err := prompt.yes("Replace the existing repository configuration?")
			if err != nil {
				return err
			}
			if !proceed {
				fmt.Fprintln(out, "Setup cancelled.")
				return nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if recoverExisting {
		fmt.Fprintln(out, "Sovrel recovery. The existing vault and offline recovery identity will be preserved.")
	} else {
		fmt.Fprintln(out, "Sovrel setup. The recovery key is already installed.")
	}
	kinds := "s3/local"
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		kinds += "/smb"
	}
	kind, err := prompt.ask("Repository type ("+kinds+")", "s3")
	if err != nil {
		return err
	}
	if kind != "s3" && kind != "local" && !(kind == "smb" && (runtime.GOOS == "windows" || runtime.GOOS == "darwin")) {
		return fmt.Errorf("choose %s", kinds)
	}
	hostname, _ := os.Hostname()
	if !nameOK(hostname) {
		hostname = "backup-host"
	}
	host, err := prompt.ask("Host name", hostname)
	if err != nil || !nameOK(host) {
		return errors.New("host name must contain only letters, numbers, dots, underscores or hyphens")
	}
	repository := map[string]any{}
	if kind == "s3" {
		bucket, err := prompt.ask("S3 bucket", "")
		if err != nil || bucket == "" || bucket == "change-me" || strings.ContainsAny(bucket, " /\\") {
			return errors.New("enter a real S3 bucket name")
		}
		region, err := prompt.ask("S3 region", "eu-west-1")
		if err != nil || region == "" {
			return errors.New("enter an S3 region")
		}
		endpoint, err := prompt.ask("S3 endpoint (leave empty for AWS)", "")
		if err != nil {
			return err
		}
		defaultPrefix := "sovrel/" + host
		if !recoverExisting {
			var suffix [6]byte
			if _, err := rand.Read(suffix[:]); err != nil {
				return err
			}
			defaultPrefix += "/" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(suffix[:])
		}
		prefix, err := prompt.ask("Repository prefix", defaultPrefix)
		if err != nil || prefix == "" || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") {
			return errors.New("enter a relative repository prefix without '..'")
		}
		repository["bucket"] = bucket
		repository["region"] = region
		repository["prefix"] = prefix
		if endpoint != "" {
			if !strings.HasPrefix(endpoint, "https://") {
				return errors.New("S3 endpoint must use HTTPS")
			}
			repository["endpoint"] = endpoint
		}
		pathStyleDefault := "n"
		if endpoint != "" {
			pathStyleDefault = "y"
		}
		pathStyle, err := prompt.ask("Use path-style S3 addressing (y/n)", pathStyleDefault)
		if err != nil {
			return err
		}
		switch strings.ToLower(pathStyle) {
		case "y", "yes":
			repository["path_style"] = true
		case "n", "no":
			repository["path_style"] = false
		default:
			return errors.New("path-style addressing must be y or n")
		}
		accessKey, err := prompt.secret("S3 access key ID (hidden)")
		if err != nil || accessKey == "" {
			return errors.New("provide an S3 access key ID")
		}
		secretKey, err := prompt.secret("S3 secret access key (hidden)")
		if err != nil || secretKey == "" {
			return errors.New("provide an S3 secret access key")
		}
		sessionToken, err := prompt.secret("S3 session token (optional, hidden)")
		if err != nil {
			return err
		}
		repository["access_key_id"] = accessKey
		repository["secret_access_key"] = secretKey
		if sessionToken != "" {
			repository["session_token"] = sessionToken
		}
	} else if kind == "smb" {
		share, err := prompt.ask("SMB share (//server/share)", "")
		if err != nil || !strings.HasPrefix(share, "//") {
			return errors.New("enter an SMB share as //server/share")
		}
		username, err := prompt.ask("SMB username", "")
		if err != nil || username == "" {
			return errors.New("enter an SMB username")
		}
		password, err := prompt.secret("SMB password (hidden)")
		if err != nil || password == "" {
			return errors.New("enter an SMB password")
		}
		domain, err := prompt.ask("SMB domain (optional)", "")
		if err != nil {
			return err
		}
		defaultPrefix := "sovrel/" + host
		if !recoverExisting {
			var suffix [6]byte
			if _, err := rand.Read(suffix[:]); err != nil {
				return err
			}
			defaultPrefix += "/" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(suffix[:])
		}
		prefix, err := prompt.ask("Repository prefix", defaultPrefix)
		if err != nil || prefix == "" || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") {
			return errors.New("enter a relative repository prefix without '..'")
		}
		repository["prefix"] = prefix
		repository["smb"] = map[string]any{"share": share, "username": username, "password": password, "domain": domain}
	} else {
		path, err := prompt.ask("Local repository directory", layout.localRepo)
		if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return errors.New("local repository must be an absolute clean path")
		}
		repository["local_path"] = path
	}
	source, err := prompt.ask("Directory to back up", "")
	if err != nil || !filepath.IsAbs(source) {
		return errors.New("source must be an absolute path")
	}
	source = filepath.Clean(source)
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return errors.New("source directory does not exist")
	}
	protected := setupProtectedPaths(layout)
	for _, path := range protected {
		if source == path || strings.HasPrefix(source, path+string(filepath.Separator)) {
			return errors.New("source directory cannot be inside Sovrel administration, state or recovery data")
		}
	}
	if kind == "local" {
		path := repository["local_path"].(string)
		if source == path || strings.HasPrefix(source, path+string(filepath.Separator)) {
			return errors.New("source directory cannot be inside the local repository")
		}
	}
	job, err := prompt.ask("Backup name (optional; blank generates one)", "")
	if err != nil || (job != "" && !nameOK(job)) {
		return errors.New("invalid backup name")
	}
	daysText, err := prompt.ask("Retention in days", "30")
	if err != nil {
		return err
	}
	days, err := strconv.Atoi(daysText)
	if err != nil || days < 1 || days > 36500 {
		return errors.New("retention must be between 1 and 36500 days")
	}
	backupTime, err := prompt.ask("Daily backup time (HH:MM, server local time)", "02:15")
	if err != nil {
		return err
	}
	if len(backupTime) != 5 {
		return errors.New("daily backup time must be HH:MM")
	}
	if _, err := time.Parse("15:04", backupTime); err != nil {
		return errors.New("daily backup time must be HH:MM")
	}
	backupInterval, err := prompt.ask("Backup cadence (daily/off/6h/24h)", "daily")
	if err != nil {
		return err
	}
	if err := validateBackupInterval(backupInterval); err != nil {
		return err
	}
	verifyInterval, err := prompt.ask("Repository check cadence (off/24h/7d)", "24h")
	if err != nil {
		return err
	}
	if _, err := parseScheduleInterval(verifyInterval); err != nil {
		return fmt.Errorf("verification cadence: %w", err)
	}
	pruneInterval, err := prompt.ask("Retention cleanup cadence (off/7d; requires delete access)", "7d")
	if err != nil {
		return err
	}
	if _, err := parseScheduleInterval(pruneInterval); err != nil {
		return fmt.Errorf("retention cleanup cadence: %w", err)
	}
	verifyText, err := prompt.ask("Verification interval in days", "30")
	if err != nil {
		return err
	}
	verifyDays, err := strconv.Atoi(verifyText)
	if err != nil || verifyDays < 1 || verifyDays > 3650 {
		return errors.New("verification interval must be between 1 and 3650 days")
	}
	compression, err := prompt.ask("Compression (auto/balanced/off)", "auto")
	if err != nil {
		return err
	}
	if err := validateCompression(compression); err != nil {
		return err
	}
	encryptionMode := vault.EncryptionAES
	if recoverExisting {
		encryptionMode, err = vault.LocalEncryption(layout.vault)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Existing repository encryption: %s\n", encryptionMode)
	} else {
		answer, e := prompt.ask("Backup encryption (aes-256-gcm/xchacha20-poly1305/off)", vault.EncryptionAES)
		if e != nil {
			return e
		}
		encryptionMode, err = vault.NormalizeEncryption(answer)
		if err != nil {
			return err
		}
		if encryptionMode == vault.EncryptionOff {
			fmt.Fprintln(out, "Backup content and metadata will be readable by anyone with repository access.")
		}
	}
	secretChoice := "phrase"
	if !recoverExisting {
		secretChoice, err = prompt.ask("Local secret type (random/phrase)", "random")
		if err != nil || (secretChoice != "random" && secretChoice != "phrase") {
			return errors.New("local secret type must be random or phrase")
		}
	}
	var phrase []byte
	if secretChoice == "phrase" {
		phrase, err = prompt.passphrase()
		if err != nil {
			return err
		}
		defer clear(phrase)
	}
	secretMode := "file"
	if secretChoice == "phrase" {
		secretMode = "phrase"
	}
	fileBackup := map[string]any{"path": source}
	if job != "" {
		fileBackup["name"] = job
	}
	if kind == "local" {
		protected = append(protected, repository["local_path"].(string))
	}
	config := map[string]any{
		"host": host, "repository": repository, "cache_dir": layout.cache,
		"local_vault": layout.vault, "secret_file": layout.secret, "secret_mode": secretMode,
		"recovery_public_key": layout.public, "protected_paths": protected,
		"verify_days": verifyDays, "backup_time": backupTime, "backup_interval": backupInterval,
		"verify_interval": verifyInterval, "prune_interval": pruneInterval,
		"compression": compression, "retention_days": days,
		"encryption": encryptionMode,
		"backups":    []map[string]any{fileBackup},
	}
	encoded, err := yaml.Marshal(config)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\nRepository: %s\nSource: %s\nRetention: %d days\nEncryption: %s\nBackup cadence: %s\nVerification cadence: %s\nRetention cleanup cadence: %s\n", kind, source, days, encryptionMode, backupInterval, verifyInterval, pruneInterval)
	confirmation := "Save this configuration and initialize the repository?"
	if recoverExisting {
		confirmation = "Restore this configuration and unlock the existing repository?"
	}
	proceed, err := prompt.yes(confirmation)
	if err != nil {
		return err
	}
	if !proceed {
		fmt.Fprintln(out, "Setup cancelled.")
		return nil
	}
	uid, gid, err := setupIdentity(layout)
	if err != nil {
		return err
	}
	var secretContent []byte
	if secretMode == "phrase" {
		secretContent = append(append([]byte(nil), phrase...), '\n')
	} else {
		secretContent = make([]byte, 32)
		if _, err := rand.Read(secretContent); err != nil {
			return err
		}
	}
	defer clear(secretContent)
	if kind == "local" {
		path := repository["local_path"].(string)
		if err := privatefile.CheckRootPathForWrite(path); err != nil {
			return err
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(path, 0700); err != nil {
				return err
			}
			created, err := os.Open(path)
			if err != nil {
				return err
			}
			defer created.Close()
			if err := privatefile.RestrictOpen(created, 0700); err != nil {
				return err
			}
			if uid != os.Geteuid() || gid != os.Getegid() {
				if err := created.Chown(uid, gid); err != nil {
					return err
				}
			}
		} else if err != nil {
			return err
		}
	}
	configUID, configGID, mode := uid, gid, os.FileMode(0600)
	if layout.user != "" {
		configUID, mode = 0, 0640
	}
	if recoverExisting {
		fingerprintData, err := os.ReadFile(filepath.Join(layout.kit, "fingerprint.txt"))
		if err != nil {
			return err
		}
		fingerprint := strings.TrimSpace(string(fingerprintData))
		var pending Config
		if err := yaml.Unmarshal(encoded, &pending); err != nil {
			return err
		}
		s, err := store.New(ctx, pending.Repository)
		if err != nil {
			return err
		}
		if closer, ok := s.(io.Closer); ok {
			defer closer.Close()
		}
		if err := vault.CheckRecoverySource(ctx, s, layout.vault, filepath.Join(layout.kit, "public.json"), fingerprint); err != nil {
			return fmt.Errorf("existing local and remote repositories do not match: %w", err)
		}
		if _, err := vault.Recover(ctx, s, filepath.Join(layout.kit, "private.json"), fingerprint); err != nil {
			return fmt.Errorf("existing remote repository could not be verified: %w", err)
		}
		publicData, err := os.ReadFile(filepath.Join(layout.kit, "public.json"))
		if err != nil {
			return err
		}
		publicMode := os.FileMode(0600)
		if layout.user != "" {
			publicMode = 0640
		}
		if err := writeSetupFile(layout.public, publicData, publicMode, configUID, configGID); err != nil {
			return err
		}
		if err := writeSetupFile(layout.secret, secretContent, 0600, uid, gid); err != nil {
			return err
		}
		if err := writeSetupFile(layout.config, encoded, mode, configUID, configGID); err != nil {
			return err
		}
		if _, err := readConfig(layout.config); err != nil {
			return fmt.Errorf("generated configuration is invalid: %w", err)
		}
		rebound, err := vault.RebindLocal(ctx, s, layout.vault, layout.secret, filepath.Join(layout.kit, "private.json"), layout.public, fingerprint)
		if err != nil {
			return fmt.Errorf("local vault recovery failed: %w", err)
		}
		fmt.Fprintf(out, "Existing repository recovered. Fingerprint: %s\n", rebound.Fingerprint())
	} else {
		if err := writeSetupFile(layout.secret, secretContent, 0600, uid, gid); err != nil {
			return err
		}
		if err := writeSetupFile(layout.config, encoded, mode, configUID, configGID); err != nil {
			return err
		}
		if _, err := readConfig(layout.config); err != nil {
			return fmt.Errorf("generated configuration is invalid: %w", err)
		}
		command := initCommand(ctx, layout)
		output, err := command.CombinedOutput()
		fmt.Fprint(out, string(output))
		if err != nil {
			return fmt.Errorf("repository initialization failed: %w", err)
		}
		if err := saveFingerprint(layout, string(output)); err != nil {
			return err
		}
		if secretMode == "phrase" {
			fmt.Fprintf(out, "Your phrase can recover this repository on another computer. Copy %s off this machine as an additional recovery method.\n", layout.kit)
		} else {
			fmt.Fprintf(out, "Copy %s and its fingerprint off this machine; this plan has no recovery phrase.\n", layout.kit)
		}
	}
	if layout.admin == macSystemAdmin {
		if _, err := os.Lstat(layout.config + ".agent-disabled"); errors.Is(err, os.ErrNotExist) {
			if err := enableAgentService(ctx, layout.config, "root", out); err != nil {
				return fmt.Errorf("system plan saved, could not enable the root agent: %w", err)
			}
		} else if err != nil {
			return err
		}
		fmt.Fprintf(out, "Check the system plan with sudo '%s' agent status.\n", macProtectedCLI)
	} else if layout.user != "" {
		if _, err := os.Stat("/run/systemd/system"); err == nil && !layout.plan {
			// A fresh system installation has already enabled the privileged
			// supervisor. On older installs, start it after the first setup.
			_, disabled := os.Lstat(layout.config + ".agent-disabled")
			if _, err := os.Lstat("/etc/systemd/system/sovrel-daemon.service"); errors.Is(err, os.ErrNotExist) && errors.Is(disabled, os.ErrNotExist) {
				if err := enableAgentService(ctx, layout.config, "root", out); err != nil {
					return err
				}
			}
		}
		planFlag := ""
		if layout.plan {
			planFlag = " --plan " + layout.planName
		}
		fmt.Fprintf(out, "Run a manual backup: sudo /usr/local/bin/sovrel%s backup --all\n", planFlag)
	} else if runtime.GOOS == "linux" {
		fmt.Fprintln(out, "Check the DSM agent with sudo /volume1/sovrel-admin/bin/sovrel agent status. Use only one scheduler.")
	} else {
		planFlag := ""
		if layout.plan {
			planFlag = " --plan " + layout.planName
		}
		fmt.Fprintf(out, "Run a manual backup: %s%s backup --all\n", layout.bin, planFlag)
		fmt.Fprintln(out, "Check the background agent with: sovrel agent status")
	}
	return nil
}
