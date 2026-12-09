//go:build darwin

package model

import (
	"time"

	"golang.org/x/sys/unix"
)

func readProcess(pid int) (processInfo, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return processInfo{}, err
	}

	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return processInfo{}, err
	}

	argv, err := parseProcArgs2(raw)
	if err != nil {
		return processInfo{}, err
	}

	return processInfo{Ppid: int(kp.Eproc.Ppid), Argv: argv, Start: kinfoStart(kp)}, nil
}

func kinfoStart(kp *unix.KinfoProc) time.Time {
	tv := kp.Proc.P_starttime
	return time.Unix(int64(tv.Sec), int64(tv.Usec)*int64(time.Microsecond))
}

func listProcesses() ([]Process, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}

	out := make([]Process, 0, len(all))
	for i := range all {
		kp := &all[i]
		pid := int(kp.Proc.P_pid)
		if pid <= 0 {
			continue
		}

		p := Process{Pid: pid, Ppid: int(kp.Eproc.Ppid), Started: kinfoStart(kp)}
		if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
			if argv, err := parseProcArgs2(raw); err == nil {
				p.Argv = argv
			}
		}
		out = append(out, p)
	}

	return out, nil
}
