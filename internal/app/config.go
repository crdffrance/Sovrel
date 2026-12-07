package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	ds "github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type Config struct {
	ProtectedPaths []string     `yaml:"protected_paths"`
	Host           string       `yaml:"host"`
	Repository     store.Config `yaml:"repository"`
	CacheDir       string       `yaml:"cache_dir"`
	LocalVault     string       `yaml:"local_vault"`
	SecretFile     string       `yaml:"secret_file"`
	SecretMode     string       `yaml:"secret_mode"`
	PublicKey      string       `yaml:"recovery_public_key"`
	VerifyDays     int          `yaml:"verify_days"`
	Compression    string       `yaml:"compression"`
	Jobs           []model.Job  `yaml:"backups"`
}

func nameOK(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r) {
			return false
		}
	}
	return true
}

func readConfig(path string) (Config, error) {
	var c Config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if err = d.Decode(&c); err != nil {
		return c, err
	}
	var next any
	if err = d.Decode(&next); !errors.Is(err, io.EOF) {
		return c, errors.New("expected exactly one YAML configuration document")
	}
	if c.Host == "" {
		c.Host, err = os.Hostname()
		if err != nil {
			return c, err
		}
	}
	if !nameOK(c.Host) {
		return c, errors.New("invalid host identifier")
	}
	if (c.Repository.AccessKeyID == "") != (c.Repository.SecretAccessKey == "") ||
		(c.Repository.SessionToken != "" && c.Repository.AccessKeyID == "") {
		return c, errors.New("repository access_key_id and secret_access_key must be set together; session_token requires both")
	}
	if c.Repository.LocalPath != "" && c.Repository.AccessKeyID != "" {
		return c, errors.New("local repository cannot use S3 credentials")
	}
	if c.Repository.AccessKeyID != "" {
		info, err := f.Stat()
		if err != nil {
			return c, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 {
			return c, errors.New("config with S3 keys must be a regular file, unreadable by others and not group-writable")
		}
	}
	if c.VerifyDays == 0 {
		c.VerifyDays = 30
	}
	if c.VerifyDays < 1 || c.VerifyDays > 3650 {
		return c, errors.New("verify_days must be between 1 and 3650")
	}
	if c.Compression == "" {
		c.Compression = "auto"
	}
	if c.Compression != "auto" && c.Compression != "off" {
		return c, errors.New("compression must be auto or off")
	}
	if c.SecretMode == "" {
		c.SecretMode = "file"
	}
	if c.SecretMode != "file" && c.SecretMode != "phrase" {
		return c, errors.New("secret_mode must be file or phrase")
	}
	if !filepath.IsAbs(c.CacheDir) {
		return c, errors.New("cache_dir must be an absolute local path")
	}
	for _, p := range []string{c.SecretFile, c.LocalVault, c.PublicKey, c.Repository.LocalPath} {
		if p != "" && !filepath.IsAbs(p) {
			return c, fmt.Errorf("expected absolute path: %q", p)
		}
	}
	for _, p := range c.ProtectedPaths {
		if !filepath.IsAbs(p) {
			return c, fmt.Errorf("protected path must be absolute: %q", p)
		}
	}
	seen := make(map[string]bool)
	for i := range c.Jobs {
		j := &c.Jobs[i]
		if !nameOK(j.Name) || seen[j.Name] {
			return c, fmt.Errorf("invalid or duplicate backup name %q", j.Name)
		}
		seen[j.Name] = true
		if (len(j.Roots) == 0) == (j.Database == nil) {
			return c, fmt.Errorf("%s: specify either roots or database", j.Name)
		}
		if j.RetentionDays < 0 || j.RetentionDays > 36500 {
			return c, fmt.Errorf("%s: invalid retention_days", j.Name)
		}
		names := make(map[string]bool)
		for _, root := range j.Roots {
			if !nameOK(root.Name) || names[root.Name] || !filepath.IsAbs(root.Path) {
				return c, fmt.Errorf("%s: invalid or duplicate root %q", j.Name, root.Name)
			}
			names[root.Name] = true
			if root.Marker != "" && (!fs.ValidPath(root.Marker) || root.Marker == ".") {
				return c, fmt.Errorf("%s: invalid marker", root.Name)
			}
			for _, patterns := range [][]string{root.Include, root.Exclude} {
				for _, pattern := range patterns {
					if !fs.ValidPath(pattern) || pattern == "." || !ds.ValidatePattern(pattern) {
						return c, fmt.Errorf("%s: invalid relative pattern %q", root.Name, pattern)
					}
				}
			}
		}
		if db := j.Database; db != nil {
			if db.Engine != "mysql" && db.Engine != "mariadb" {
				return c, fmt.Errorf("%s: unknown database engine", j.Name)
			}
			if db.Name == "" || strings.HasPrefix(db.Name, "-") || strings.ContainsAny(db.Name, "\x00\r\n") || !filepath.IsAbs(db.DefaultsFile) {
				return c, fmt.Errorf("%s: expected database name and absolute defaults_file", j.Name)
			}
		}
	}
	return c, nil
}

func (c Config) options(configPath string) model.Options {
	exclude := []string{configPath, c.CacheDir, c.LocalVault, c.SecretFile, c.PublicKey, c.Repository.LocalPath}
	if p := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); p != "" {
		exclude = append(exclude, p)
	} else if h, err := os.UserHomeDir(); err == nil {
		exclude = append(exclude, filepath.Join(h, ".aws", "credentials"))
	}
	exclude = append(exclude, c.ProtectedPaths...)
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		exclude = append(exclude, p)
	}
	for _, j := range c.Jobs {
		if j.Database != nil {
			exclude = append(exclude, j.Database.DefaultsFile)
		}
	}
	var paths []string
	for _, p := range exclude {
		if p != "" {
			abs, _ := filepath.Abs(p)
			paths = append(paths, abs)
		}
	}
	return model.Options{Host: c.Host, CacheDir: c.CacheDir, Compression: c.Compression, ExcludePaths: paths}
}
