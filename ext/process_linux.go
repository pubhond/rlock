package ext

import "syscall"

// endWithParent stops the program when rlock itself is killed, which Linux can do.
func endWithParent(attr *syscall.SysProcAttr) { attr.Pdeathsig = syscall.SIGKILL }
