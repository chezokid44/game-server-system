package main

import (
	"fmt"
	"os"
	"syscall"
)

// runAsDataOwner switches to the owner of dataDir when gsagent runs as root
// and the data directory belongs to another user (the "gsagent" service
// user). That way "sudo gsagent user add ..." and friends never leave
// root-owned files the service cannot read, and game servers never run as
// root by accident.
func runAsDataOwner(dataDir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Stat(dataDir)
	if err != nil {
		return nil // does not exist yet: created by whoever runs us
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return nil
	}
	if err := syscall.Setgroups([]int{int(st.Gid)}); err != nil {
		return fmt.Errorf("switching to the data folder's owner: %w", err)
	}
	if err := syscall.Setgid(int(st.Gid)); err != nil {
		return fmt.Errorf("switching to the data folder's owner: %w", err)
	}
	if err := syscall.Setuid(int(st.Uid)); err != nil {
		return fmt.Errorf("switching to the data folder's owner: %w", err)
	}
	return nil
}
