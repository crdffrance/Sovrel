//go:build linux || darwin

package filemeta

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"runtime"
	"strings"
	"unicode/utf8"
)

// Never transfer Linux capabilities, security labels or internal filesystem controls.
func supported(name string) bool {
	if runtime.GOOS == "linux" {
		return strings.HasPrefix(name, "user.") || name == "system.posix_acl_access" || name == "system.posix_acl_default"
	}
	return name == "com.apple.FinderInfo" || name == "com.apple.ResourceFork" || name == "com.apple.metadata:_kMDItemUserTags" || name == "com.apple.quarantine" || strings.HasPrefix(name, "user.")
}
func Read(f *os.File) (map[string][]byte, error) {
	fd := int(f.Fd())
	n, err := unix.Flistxattr(fd, nil)
	if errors.Is(err, unix.ENOTSUP) || n == 0 && err == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if n > 1<<20 {
		return nil, errors.New("attribute list exceeds 1 MiB")
	}
	names := make([]byte, n)
	n, err = unix.Flistxattr(fd, names)
	if err != nil {
		return nil, err
	}
	attrs := map[string][]byte{}
	left := 4 << 20
	for _, name := range strings.Split(string(names[:n]), "\x00") {
		if !supported(name) {
			continue
		}
		size, e := unix.Fgetxattr(fd, name, nil)
		if e != nil {
			return nil, e
		}
		if size > left || !utf8.ValidString(name) {
			return nil, errors.New("unsupported attribute name or more than 4 MiB of attributes")
		}
		data := make([]byte, size)
		if n, e := unix.Fgetxattr(fd, name, data); e != nil || n != size {
			return nil, fmt.Errorf("read attribute %q: changed or unavailable", name)
		}
		attrs[name] = data
		left -= size
	}
	return attrs, nil
}

func Apply(f *os.File, attrs map[string][]byte) error {
	for name, data := range attrs {
		if !supported(name) {
			return fmt.Errorf("unsupported attribute %q", name)
		}
		if err := unix.Fsetxattr(int(f.Fd()), name, data, 0); err != nil {
			return err
		}
	}
	return nil
}
