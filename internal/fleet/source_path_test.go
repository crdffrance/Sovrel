package fleet

import (
	"strings"
	"testing"
)

func TestSourcePathPlatforms(t *testing.T) {
	for _, s := range []string{"/", "/var/www", "/Users/Léa/Documents 📂", "/d'Angers/Clients + devis (1)", "C:\\", "D:\\Users\\Léa\\Photos", "\\\\nas\\Backups\\Données", "/tmp/<b>"} {
		if !ValidSourcePath(s) {
			t.Errorf("valid path %q", s)
		}
	}
	for _, s := range []string{"", "../data", "/tmp/../root", "/bad\nline", "/a\u202eb", "\\\\?\\C:\\Users", "C:relative", "http://host/t", "smb://user:pass@server/share", "\\\\host", "/a//b", "/" + strings.Repeat("x", 4096)} {
		if ValidSourcePath(s) {
			t.Errorf("invalid path %q", s)
		}
	}
}
