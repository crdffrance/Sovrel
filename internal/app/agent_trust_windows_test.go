//go:build windows

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsSystemDescriptorExcludesDesktopUser(t *testing.T) {
	cases := []struct {
		name, sddl string
		valid      bool
	}{
		{"administrators and SYSTEM", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)", true},
		{"SYSTEM owner", "O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)", true},
		{"inherited permissions", "O:BAD:(A;;FA;;;SY)(A;;FA;;;BA)", false},
		{"desktop user access", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;S-1-5-21-1-2-3-1001)", false},
		{"desktop user owner", "O:S-1-5-21-1-2-3-1001D:P(A;;FA;;;SY)(A;;FA;;;BA)", false},
		{"users group access", "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)", false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(test.sddl)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkWindowsSystemDescriptor(sd); (err == nil) != test.valid {
				t.Fatalf("valid=%t, error=%v", test.valid, err)
			}
		})
	}
}

func TestWindowsAgentPathRejectsDesktopWritableConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte("backups: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;S-1-5-21-1-2-3-1001)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkWindowsAgentPath(file, false, false); !errors.Is(err, ErrWindowsProfileACL) {
		t.Fatalf("desktop-owned configuration did not require a profile review: %v", err)
	}
}

func TestWindowsPathWithinProfile(t *testing.T) {
	root := `C:\ProgramData\Sovrel`
	if !windowsPathWithin(root, `c:\programdata\sovrel\plans\a\config.yaml`) {
		t.Fatal("valid plan path was rejected")
	}
	for _, candidate := range []string{`C:\ProgramData\Sovrel-Other\config.yaml`, `C:\ProgramData\Sovrel\..\Other\config.yaml`} {
		if windowsPathWithin(root, candidate) {
			t.Fatalf("accepted path outside profile: %s", candidate)
		}
	}
	if !strings.EqualFold(filepath.Clean(root), filepath.Clean(`c:\programdata\sovrel`)) {
		t.Fatal("case folding assumption changed")
	}
}

func TestWindowsAgentPlanSealDetectsChangedConfiguration(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("backups: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := windowsAgentPlanManifest(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].Name != "default" {
		t.Fatalf("unexpected plan manifest: %#v", before)
	}
	if err := os.WriteFile(config, []byte("backups: [{name: added}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := windowsAgentPlanManifest(config)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].SHA256 == after[0].SHA256 {
		t.Fatal("modified plan kept the same seal")
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	missing, err := windowsAgentPlanManifest(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("removed plan still present: %#v", missing)
	}
}

func TestWindowsEndpointSummaryRedactsCredentials(t *testing.T) {
	actual := redactedWindowsEndpoint("https://user:password@s3.example.invalid/path?secret=hidden#fragment")
	if actual != "https://s3.example.invalid/path" {
		t.Fatalf("unsafe endpoint summary: %s", actual)
	}
}

func TestWindowsSetupIgnoresProgramDataEnvironmentOverride(t *testing.T) {
	t.Setenv("ProgramData", `C:\attacker-profile`)
	layout, err := installedSetupLayout()
	if err != nil {
		t.Fatal(err)
	}
	actual, err := windowsProgramDataPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(layout.admin, filepath.Join(actual, "Sovrel")) {
		t.Fatalf("setup used an untrusted ProgramData override: %s", layout.admin)
	}
}
