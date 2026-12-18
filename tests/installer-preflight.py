"""Run only isolated installer preflight fragments. No installer is invoked."""
import os
import subprocess
import tempfile
from pathlib import Path

packaging = Path(__file__).resolve().parents[1] / "packaging"


def run(fragment, root, **env):
    return subprocess.run(
        ["/bin/sh", "-ec", fragment], cwd=root,
        env={"PATH": "/usr/bin:/bin", **env}, capture_output=True, text=True,
    )


def test_mac(root):
    script = (packaging / "uninstall-macos.sh").read_text()
    start = script.index('if [ "$keep" -eq 0 ]; then\n  desktop_profile=')
    end = script.index('if [ -n "\x24{SUDO_USER:-}"', start)
    assert start < end < script.index("rm -rf /private/var/root")
    assert end < script.index("rm -f /Library/LaunchDaemons/")
    body = script[start:end].replace("/Library/Application Support/Sovrel", "profile")
    assert "rm " not in body and "sudo" not in body
    fixture = """
    keep=0
    account=test
    id() { echo 501; }
    stat() { echo "$owner"; }
    launchctl() {
      echo "$@" >>calls
      case "$*" in
        'print system') return 0 ;;
        'print system/com.sovrel.agent') [ "$stuck" = yes ] ;;
        'bootout system/com.sovrel.agent') return 0 ;;
        *) return 1 ;;
      esac
    }
    """
    (root / "profile").mkdir()
    witness = root / "profile" / "kit"
    witness.write_text("test")
    assert run(fixture+body,root,owner="502",stuck="no").returncode
    assert not (root/"calls").exists()
    assert run(fixture+body,root,owner="501",stuck="yes").returncode
    assert run(fixture+body,root,owner="501",stuck="no").returncode == 0
    assert witness.read_text() == "test"


def test_system_s3(root):
    for platform in ["linux", "dsm"]:
        script = (packaging / ("install-"+platform+".sh")).read_text()
        start = script.index('  if [ -n "$bucket" ] && [ "$(config_get repository_has_credentials)"')
        body = script[start:script.index("\nfi\n",start)].replace("/var/lib/sovrel","state")
        assert "install " not in body and "rm " not in body
        fixture = """
        bucket=test
        credentials_source=legacy
        credentials_dest=missing
        config_get() { echo "$inline"; }
        fail() { exit 1; }
        """
        assert run(fixture+body,root,inline="false").returncode
        assert run(fixture+body,root,inline="true").returncode == 0
        assert run(fixture+body,root,inline="false",AWS_ACCESS_KEY_ID="test").returncode
        assert run(fixture+body,root,inline="false",AWS_ACCESS_KEY_ID="test",
                   AWS_SECRET_ACCESS_KEY="test").returncode == 0


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as folder:
        test_mac(Path(folder))
        test_system_s3(Path(folder))
    print("Installer preflight checks passed")
