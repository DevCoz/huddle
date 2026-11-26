//go:build windows

package client

import "syscall"

const (
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
)

func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: detachedProcess | createNewProcessGroup,
	}
}
