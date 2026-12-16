package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteProfile(t *testing.T) {
	for typ, fields := range map[string]string{
		"sftp":     "host = example.invalid\nuser = test\npass = fake\nknown_hosts_file = " + filepath.Join(t.TempDir(), "known"),
		"webdav":   "url = https://example.invalid/data",
		"drive":    "token = {}\nscope = drive.file",
		"onedrive": "token = {}\ndrive_id = test",
		"b2":       "account = fake\nkey = mock",
	} {
		r := Config{Prefix: "bucket/replica", Remote: &RemoteConfig{Provider: typ, ConfigFile: filepath.Join(t.TempDir(), "profile")}}
		if e := ValidateRemote(r); e != nil {
			t.Fatal(e)
		}
		profile := "[sovrel]\ntype = " + typ + "\n" + fields + "\n"
		if e := validateProfile(typ, strings.NewReader(profile)); e != nil {
			t.Fatal(typ, e)
		}
		for _, extra := range []string{"[other]\ntype = local", "type = alias", "ssh = unsafe", "password_command = unsafe", "shell_type = unix", "endpoint = https://example.invalid", "pass = abc\npass = fake"} {
			if validateProfile(typ, strings.NewReader(profile+extra)) == nil {
				t.Fatal("unexpected override", typ, extra)
			}
		}
		for _, key := range []string{"../out", "-option", "nested/../out", "remote:bucket", "folder/", "file\nother", "/abs"} {
			r.Prefix = key
			if ValidateRemote(r) == nil {
				t.Fatal("invalid remote prefix", key)
			}
		}
	}
	for k, v := range map[string]string{"webdav": "url = http://example.invalid", "sftp": "user = a\nhost = test\npass = test"} {
		if validateProfile(k, strings.NewReader("[sovrel]\ntype = "+k+"\n"+v)) == nil {
			t.Fatal("insecure profile", k)
		}
	}
	var r remoteCopy
	if r.PutNew(context.Background(), "control/lock-v1", []byte("x")) == nil || !errors.Is(r.Delete(context.Background(), "packs/example"), os.ErrPermission) {
		t.Fatal("remote allowed a mutable operation")
	}
	o := &remoteOutput{limit: 2}
	if _, err := o.Write([]byte("abcd")); err == nil {
		t.Fatal("no limit")
	}
}
