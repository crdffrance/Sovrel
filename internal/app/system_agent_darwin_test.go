package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacSystemAgentIsolation(t *testing.T) {
	desktop := macSetupLayout(macProtectedCLI, "/Users/test", false)
	system := macSetupLayout("/usr/local/bin/sovrel", "/Users/test", true)
	if system.bin != macProtectedCLI {
		t.Fatal("root setup would execute the presentation link")
	}
	root, err := macRegistrationFor(system.config)
	if err != nil {
		t.Fatal(err)
	}
	personal, err := macRegistrationFor(desktop.config)
	if err != nil {
		t.Fatal(err)
	}
	if root.service() == personal.service() || root.plist() == personal.plist() || root.account != "root" || personal.account != "" {
		t.Fatal("registration identities overlap")
	}
	if _, err := macRegistrationFor("/tmp/config.yaml"); err == nil {
		t.Fatal("accepted custom system profile")
	}
	for _, p := range []string{system.admin, system.vault, system.secret, system.kit, system.config, system.cache, system.localRepo} {
		if !strings.HasPrefix(p, "/private/var/root/") {
			t.Fatal(p)
		}
	}
	personal.account = "Test & User"
	for _, r := range []macRegistration{root, personal} {
		data := r.data("/Library/Logs/Sovrel")
		if !strings.Contains(string(data), "<key>UserName</key><string>"+xmlValue(r.account)+"</string>") ||
			!strings.Contains(string(data), "<string>"+r.config+"</string>") ||
			!strings.Contains(string(data), "<string>"+xmlValue(macProtectedCLI)+"</string>") ||
			strings.Contains(string(data), "<string>/usr/local/bin/sovrel</string>") {
			t.Fatal("wrong launchd user or configuration")
		}
		if r.account == "root" && (strings.Contains(string(data), macDesktopAdmin+"/") || strings.Contains(string(data), "desktop-agent")) {
			t.Fatal("root has desktop state")
		}
		file := filepath.Join(t.TempDir(), "agent.plist")
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/usr/bin/plutil", "-lint", file).CombinedOutput(); err != nil {
			t.Fatalf("invalid plist: %v %s", err, out)
		}
	}
}
func TestMacSystemAgentRejectsUnsafePaths(t *testing.T) {
	missing := filepath.Join("/private/tmp", "sovrel-root-cache-missing-748d034d")
	if _, err := os.Lstat(missing); os.IsNotExist(err) {
		if err := checkMacSystemPlanPath(missing, true); err == nil {
			t.Fatal("accepted a missing root cache under public /private/tmp")
		}
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "binary")
	if err := os.WriteFile(file, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0777); err != nil {
		t.Fatal(err)
	}
	if err := checkMacRootPath(file, false); err == nil {
		t.Fatal("accepted writable program")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("/usr/bin/true", link); err != nil {
		t.Fatal(err)
	}
	if err := checkMacRootPath(link, false); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestMacRootConfigRejectsWritablePath(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires an isolated root CI runner")
	}
	dir, err := os.MkdirTemp("/private/var/root", ".sovrel-config-trust-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, []byte("host: test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMacSystemPlanPath(config, false); err != nil {
		t.Fatalf("rejected a protected root config: %v", err)
	}
	if err := os.Chmod(config, 0666); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(config, config); err == nil {
		t.Fatal("accepted a root config writable by another account")
	}
	plans := filepath.Join(dir, "plans", "named")
	if err := os.MkdirAll(plans, 0700); err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(plans, "config.yaml")
	if err := os.WriteFile(named, []byte("host: named\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !macSystemConfigPath(named, config) {
		t.Fatal("named system plan is not protected")
	}
	if err := checkPrivilegedConfigFileAt(named, config); err != nil {
		t.Fatalf("rejected a protected named plan: %v", err)
	}
	if err := os.Chmod(named, 0666); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(named, config); err == nil {
		t.Fatal("accepted a named plan writable by another account")
	}
	if macSystemConfigPath(filepath.Join(dir, "plans", "..", "other", "config.yaml"), config) {
		t.Fatal("accepted a plan outside the system plans directory")
	}
}

func TestMacSystemConfigPath(t *testing.T) {
	for _, candidate := range []string{
		macSystemConfig,
		filepath.Join(plansRoot(macSystemConfig), "named", "config.yaml"),
	} {
		if !macSystemConfigPath(candidate, macSystemConfig) {
			t.Fatalf("missed installed system configuration %s", candidate)
		}
	}
	for _, candidate := range []string{
		macDesktopConfig,
		filepath.Join(plansRoot(macSystemConfig), "bad.name", "config.yaml"),
		filepath.Join(plansRoot(macSystemConfig), "named", "nested", "config.yaml"),
		filepath.Join(macSystemAdmin, "other", "config.yaml"),
	} {
		if macSystemConfigPath(candidate, macSystemConfig) {
			t.Fatalf("accepted unrelated configuration %s", candidate)
		}
	}
}

func TestMacSystemAgentRejectsExtendedACL(t *testing.T) {
	file := filepath.Join(t.TempDir(), "owned-by-test")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/chmod", "-N", file).CombinedOutput(); err != nil {
		t.Fatalf("clear fixture ACL: %v %s", err, output)
	}
	if has, err := macRootPathHasExtendedACL(file); err != nil || has {
		t.Fatalf("ordinary fixture reported as ACL protected: %t, %v", has, err)
	}
	if output, err := exec.Command("/bin/chmod", "+a", "everyone allow read", file).CombinedOutput(); err != nil {
		t.Fatalf("create fixture ACL: %v %s", err, output)
	}
	if has, err := macRootPathHasExtendedACL(file); err != nil || !has {
		t.Fatalf("extended ACL was accepted: %t, %v", has, err)
	}
}
