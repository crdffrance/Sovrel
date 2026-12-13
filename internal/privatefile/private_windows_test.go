//go:build windows

package privatefile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivateACL(t *testing.T) {
	name := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(name, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restrict(name, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckOpen(file, info); err != nil {
		t.Fatalf("protected file rejected: %v", err)
	}
	file.Close()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(name, info); err == nil {
		t.Fatal("Authenticated Users access was accepted")
	}
}

func TestPrivateACLAllowsCurrentUserWhenAdministratorsOwnFile(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDescriptor(sd); err != nil {
		t.Fatalf("current user's private access rejected: %v", err)
	}
}

func TestRestrictedDirectorySharesInheritedObjects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repository")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Restrict(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "lock")
	if err := os.WriteFile(name, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl := sd.String()
	for _, principal := range []string{"SY", "BA"} {
		if !strings.Contains(acl, ";;;"+principal+")") {
			t.Fatalf("new repository object does not grant %s access: %s", principal, acl)
		}
	}
}

func TestKeyDirectoryAllowsSafeInheritanceButRejectsOtherWriters(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;GRGX;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(parent, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "keys")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(child)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckKeyDirectory(child, info); err != nil {
		t.Fatalf("safe inherited directory rejected: %v", err)
	}
	bad, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	badDACL, _, err := bad.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(child, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, badDACL, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckKeyDirectory(child, info); err == nil {
		t.Fatal("accepted a key directory writable by all users")
	}
}

func TestRestrictOpenInstalledFixture(t *testing.T) {
	dir := os.Getenv("SOVREL_PRIVATEFILE_TEST_DIR")
	if dir == "" {
		t.Skip("requires an isolated installed Windows fixture")
	}
	file, err := os.CreateTemp(dir, ".sovrel-private-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := RestrictOpen(file, 0600); err != nil {
		t.Fatalf("restrict open installed file: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(file.Name(), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if acl := sd.String(); !strings.HasPrefix(acl, "O:BAD:P") || !strings.Contains(acl, ";;;SY)") || !strings.Contains(acl, ";;;BA)") || strings.Contains(acl, ";;;BU)") || strings.Contains(acl, ";;;AU)") {
		t.Fatalf("installed private file has unsafe ACL: %s", sd.String())
	}
}
