package cli

import "time"

func init() {
	pollEvery = time.Millisecond
	// The tests use local file remotes.
	gitAllowProtocol = "file:https:ssh"
}
