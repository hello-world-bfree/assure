package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// killTree kills vitest and its workers. A worker whose test never yields does not notice that vitest
// is gone, and would take a core from every later target.
func killTree(p *os.Process) error {
	parents, listErr := processParents()
	err := p.Kill()
	for _, pid := range descendants(parents, p.Pid) {
		child, findErr := os.FindProcess(pid)
		if findErr != nil {
			continue
		}
		if killErr := child.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			err = errors.Join(err, killErr)
		}
	}
	return errors.Join(err, listErr)
}

func descendants(parents map[int]int, root int) []int {
	children := map[int][]int{}
	for pid, parent := range parents {
		children[parent] = append(children[parent], pid)
	}
	var out []int
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		out = append(out, children[queue[0]]...)
		queue = append(queue, children[queue[0]]...)
	}
	return out
}

// processParents maps each process to its parent. It reads /proc where there is one, because slim
// container images have no ps.
func processParents() (map[int]int, error) {
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return nil, err
	}
	if len(stats) == 0 {
		out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
		if err != nil {
			return nil, fmt.Errorf("listing processes: %w", err)
		}
		return parsePS(string(out)), nil
	}
	parents := map[int]int{}
	for _, f := range stats {
		data, err := os.ReadFile(f)
		if err != nil {
			continue // the process has ended
		}
		if pid, parent, ok := parseStat(data); ok {
			parents[pid] = parent
		}
	}
	return parents, nil
}

func parsePS(out string) map[int]int {
	parents := map[int]int{}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		parent, perr := strconv.Atoi(f[1])
		if err == nil && perr == nil {
			parents[pid] = parent
		}
	}
	return parents
}

// parseStat reads "pid (command) state ppid ...". The command can hold spaces and parentheses.
func parseStat(data []byte) (pid, parent int, ok bool) {
	open, end := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if open < 0 || end < open {
		return 0, 0, false
	}
	rest := strings.Fields(string(data[end+1:]))
	if len(rest) < 2 {
		return 0, 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data[:open])))
	parent, perr := strconv.Atoi(rest[1])
	return pid, parent, err == nil && perr == nil
}
