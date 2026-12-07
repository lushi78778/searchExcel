//go:build !windows

package service

import "os/exec"

func configureWorkerProcess(_ *exec.Cmd) {}
