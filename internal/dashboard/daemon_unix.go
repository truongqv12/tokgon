//go:build !windows

package dashboard

import "os/exec"

func configureDetachedProcess(_ *exec.Cmd) {
}
