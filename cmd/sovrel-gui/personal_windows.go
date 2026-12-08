package main

import "errors"

func removePersonalData() error {
	return errors.New("personal data removal is handled by the Windows uninstaller")
}
