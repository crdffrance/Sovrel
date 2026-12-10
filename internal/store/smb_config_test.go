package store

import "testing"

func TestParseSMBPath(t *testing.T) {
	for _, tc := range []struct{ input, share, folder string }{
		{`"\\NAS\Backups\Team Files\PC\"`, "//NAS/Backups", "Team Files/PC"},
		{`smb://NAS/Backups/Team%20Files/%23Archive`, "//NAS/Backups", "Team Files/#Archive"},
		{`smb://NAS:1445/Backups`, "//NAS:1445/Backups", ""},
		{`\\?\UNC\NAS\Backups\PC`, "//NAS/Backups", "PC"},
		{`//NAS/Backups/`, "//NAS/Backups", ""},
		{`NAS/Backups`, "//NAS/Backups", ""},
		{`\\NAS\Share$\100%2F`, "//NAS/Share$", "100%2F"},
	} {
		share, folder, err := ParseSMBPath(tc.input)
		if err != nil || share != tc.share || folder != tc.folder {
			t.Errorf("%q: share %q, folder %q, error %v", tc.input, share, folder, err)
		}
	}
	for _, input := range []string{`\\NAS`, `Z:\Backups`, `\\NAS\Backups\..\other`, `smb://NAS/Backups/%2e%2e`, `smb://NAS/Backups/a%2Fb`, `smb://NAS/Backups?arg`, `smb://user:secret@NAS/Backups`} {
		if _, _, err := ParseSMBPath(input); err == nil {
			t.Errorf("accepted invalid address %q", input)
		}
	}
}

func TestSMBAccountNormalization(t *testing.T) {
	config := SMBConfig{Share: `smb://nas:1445/backups/PC`, Username: `WORKGROUP\backup`, Password: " pass ", Domain: "workgroup"}
	normalized, folder, err := config.Normalize()
	if err != nil || normalized.Share != "//nas/backups" || normalized.Username != "backup" || normalized.Domain != "WORKGROUP" || normalized.Password != config.Password || normalized.Port != 1445 || folder != "PC" {
		t.Fatalf("normalization failed: share=%q, username=%q, domain=%q, folder=%q, err=%v", normalized.Share, normalized.Username, normalized.Domain, folder, err)
	}
	config.Domain = "another-domain"
	if _, _, err := config.Normalize(); err == nil {
		t.Fatal("accepted conflicting domains")
	}
}
