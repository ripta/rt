//go:build linux

package model

import (
	"os"
	"strconv"
	"time"
)

func readProcess(pid int) (processInfo, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return processInfo{}, err
	}

	ppid, err := parseProcStatPpid(stat)
	if err != nil {
		return processInfo{}, err
	}

	ticks, err := parseProcStatStartTicks(stat)
	if err != nil {
		return processInfo{}, err
	}

	boot, err := bootTime()
	if err != nil {
		return processInfo{}, err
	}

	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return processInfo{}, err
	}
	return processInfo{Ppid: ppid, Argv: splitCmdline(cmdline), Start: procStart(boot, ticks)}, nil
}

func bootTime() (time.Time, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	return parseBootTime(raw)
}

func listProcesses() ([]Process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}

	var out []Process
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}

		info, err := readProcess(pid)
		if err != nil {
			continue
		}
		out = append(out, Process{Pid: pid, Ppid: info.Ppid, Started: info.Start, Argv: info.Argv})
	}

	return out, nil
}
