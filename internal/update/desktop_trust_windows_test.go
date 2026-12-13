//go:build windows

package update

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsDesktopUpdateTrustRejectsWritableRollback(t *testing.T) {
	cases := []struct {
		name, sddl               string
		protected, parent, valid bool
	}{
		{"protected install", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;BU)", true, false, true},
		{"inherited install", "O:BAD:(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;BU)", true, false, false},
		{"user can write previous", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;BU)", false, false, false},
		{"user owns previous", "O:S-1-5-21-1-2-3-1001D:P(A;;FA;;;SY)(A;;FA;;;BA)", false, false, false},
		{"unexpected file reader", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;AU)", false, false, false},
		{"OS program files parent", "O:" + windowsTrustedInstallerSID + "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;OICIIO;FA;;;CO)(A;;GRGX;;;BU)", false, true, true},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(item.sddl)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkWindowsUpdateDescriptor(sd, item.protected, item.parent); (err == nil) != item.valid {
				t.Fatalf("valid=%t, error=%v", item.valid, err)
			}
		})
	}
}

func TestWindowsInstalledDesktopTrustFixture(t *testing.T) {
	if os.Getenv("SOVREL_UPDATE_TRUST_FIXTURE") != "1" {
		t.Skip("requires an isolated Windows installation fixture")
	}
	targets, err := InstalledDesktopTargets()
	if err != nil {
		t.Fatal(err)
	}
	if err := requireTrustedDesktopTargets(targets); err != nil {
		t.Fatalf("installed desktop pair rejected: %v", err)
	}
	fixture := filepath.Join(filepath.Dir(targets.CLI), ".sovrel-trust-fixture.exe")
	if err := os.WriteFile(fixture, []byte("disposable fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(fixture)
	if err := requireTrustedWindowsDesktopFile(fixture); err != nil {
		t.Fatalf("admin-owned fixture rejected: %v", err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(fixture, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if err := requireTrustedWindowsDesktopFile(fixture); err == nil {
		t.Fatal("user-writable updater executable accepted")
	}
}
