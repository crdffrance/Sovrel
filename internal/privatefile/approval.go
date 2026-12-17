package privatefile

import "errors"

// ErrProfileApproval is distinct from access denied by a repository or source.
var ErrProfileApproval = errors.New("editing the installed Sovrel profile requires administrator approval")
