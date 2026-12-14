//go:build darwin

package app

import "fmt"

func validateInstalledUninstallHelper(helper string) error {
	if helper != macProtectedRoot+"/bin/sovrel-uninstall" {
		return fmt.Errorf("uninstall helper is outside the protected macOS installation: %s", helper)
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{"/Library", true},
		{"/Library/Application Support", true},
		{macProtectedRoot, true},
		{macProtectedRoot + "/bin", true},
		{helper, false},
	} {
		if err := checkMacRootPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return nil
}
