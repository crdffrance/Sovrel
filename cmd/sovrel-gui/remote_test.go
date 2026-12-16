package main

import (
	"path/filepath"
	"testing"
)

func TestRemoteDestinationForm(t *testing.T) {
	u := testDesktop(t)
	for _, recovering := range []bool{false, true} {
		f := u.storageForm(recovering, true)
		f.kind.SetSelected(s3Destination)
		f.secret.SetText("unrelated")
		f.kind.SetSelected(remoteDestination)
		file := filepath.Join(t.TempDir(), "remote.conf")
		f.remoteProfile.SetText(file)
		f.remoteCA.SetText("webdav-ca")
		f.prefix.SetText("bucket/backup")
		for _, provider := range remoteNames {
			f.remoteType.SetSelected(provider)
			req := f.request()
			if req.RemoteProfile != file || req.RepositoryType != remoteTypes[provider] || req.Prefix != "bucket/backup" || req.SecretAccessKey != "" || req.Recover != recovering || (req.RemoteCA != "") != (provider == "WebDAV") {
				t.Fatal("bad request for", provider)
			}
		}
		f.kind.SetSelected(localDestination)
		if f.request().RemoteProfile != "" {
			t.Fatal("profile carried over")
		}
	}
}
