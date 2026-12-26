// SPDX-License-Identifier: AGPL-3.0-only

// Command fakepodman stands in for podman in the tests. The adapter gives it no variable of the test, so everything it
// is told and everything it records lies in files beside its own program:
//
//	calls.jsonl   one line per call: the arguments and the names in the environment
//	image         the one image that "image exists" answers yes for
//	engine-down   "image exists" and "run" fail as an engine that does not answer does
//	wait-image, wait-run, wait-rm   a duration that the command waits first
//	fail-run      the exit code of "run", and on the further lines what it says; bd does not run
//	after-run     how "run" fails after bd ran: "exit N" and on the further lines what it says, "kill", "hold" (its
//	              output stays open), "flood" (more output than the adapter takes) or "garble" (bd's answer cannot
//	              be read, and the code is 0)
//	on            a word of bd's arguments: wait-run and after-run are then for the calls that hold it alone
//	vanish        "image exists" removes this program, so no container can start after it
//	rm-none       how many calls of "rm" find no container; each later one prints the name that it removed
//
// A "run" that waits leaves its process id in run.pid, and "rm" makes the file rm-while-running when that process is
// still there.
//
// For "run" it starts inside-bd, which lies beside it, in the folder that is mounted at /data, with the variables that
// the arguments give. It is not named bd, so a call that skips the container finds none.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var here string

func main() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(125)
	}
	here = filepath.Dir(self)
	os.Exit(run(os.Args[1:]))
}

func read(name string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(here, name)) //nolint:gosec // a file beside the fake, written by the test
	return strings.TrimSpace(string(data)), err == nil
}

func wait(name string) {
	if s, ok := read(name); ok {
		d, err := time.ParseDuration(s)
		if err == nil {
			time.Sleep(d)
		}
	}
}

func record(args []string) error {
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	line, err := json.Marshal(map[string]any{"args": args, "env": names})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(here, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // beside the fake
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.Write(append(line, '\n'))
	return err
}

func fail(code int, format string, a ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	return code
}

// chosen reports that wait-run and after-run are for this call.
func chosen(args []string) bool {
	word, ok := read("on")
	return !ok || slices.Contains(args, word)
}

func after(how string) int {
	how, said, _ := strings.Cut(how, "\n")
	switch {
	case how == "garble":
		fmt.Println("}")
		return 0
	case how == "kill":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Second)
	case how == "hold":
		// A child that keeps the output open after this program has ended.
		child := exec.Command(os.Args[0], "linger") //nolint:gosec // this program
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			return fail(125, "Error: %v", err)
		}
		return 0
	case how == "flood":
		block := []byte(strings.Repeat(" ", 1<<20))
		for range 80 {
			if _, err := os.Stdout.Write(block); err != nil {
				return 125
			}
		}
		return 0
	}
	code, err := strconv.Atoi(strings.TrimPrefix(how, "exit "))
	if err != nil {
		return fail(125, "Error: %v", err)
	}
	return fail(code, "%s", said)
}

func run(args []string) int {
	if len(args) == 1 && args[0] == "linger" {
		time.Sleep(4 * time.Second)
		return 0
	}
	if err := record(args); err != nil {
		return fail(125, "Error: %v", err)
	}
	_, down := read("engine-down")
	switch {
	case len(args) == 3 && args[0] == "image" && args[1] == "exists":
		wait("wait-image")
		if _, ok := read("vanish"); ok {
			if err := os.Remove(filepath.Join(here, "podman")); err != nil {
				return fail(125, "Error: %v", err)
			}
		}
		if down {
			return fail(125, "Error: unable to connect to Podman")
		}
		if image, ok := read("image"); ok && image == args[2] {
			return 0
		}
		return 1
	case len(args) > 0 && args[0] == "rm":
		wait("wait-rm")
		if pid, ok := read("run.pid"); ok {
			if n, err := strconv.Atoi(pid); err == nil && syscall.Kill(n, 0) == nil {
				_ = os.WriteFile(filepath.Join(here, "rm-while-running"), nil, 0o600)
			}
		}
		if s, ok := read("rm-none"); ok {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				_ = os.WriteFile(filepath.Join(here, "rm-none"), []byte(strconv.Itoa(n-1)), 0o600)
				return 0
			}
		}
		fmt.Println(args[len(args)-1])
		return 0
	case len(args) > 0 && args[0] == "run":
		if _, waits := read("wait-run"); waits && chosen(args) {
			_ = os.WriteFile(filepath.Join(here, "run.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
			wait("wait-run")
		}
		if down {
			return fail(125, "Error: unable to connect to Podman")
		}
		if s, ok := read("fail-run"); ok {
			code, said, _ := strings.Cut(s, "\n")
			n, err := strconv.Atoi(code)
			if err != nil {
				return fail(125, "Error: %v", err)
			}
			return fail(n, "%s", said)
		}
		code := container(args[1:])
		if how, ok := read("after-run"); ok && chosen(args) {
			return after(how)
		}
		return code
	}
	return fail(125, "Error: unrecognized command")
}

// container runs inside-bd as the container of args would run bd.
func container(args []string) int {
	var data, image string
	var stdin bool
	var env, bd []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--name", "--timeout", "--cpus", "--memory", "--network", "--entrypoint", "-w":
			i++
		case "-v":
			i++
			if from, ok := strings.CutSuffix(args[i], ":/data:z"); ok {
				data = from
			}
		case "-e":
			i++
			env = append(env, args[i])
		case "-i":
			stdin = true
		case "--rm":
		default:
			if !strings.HasPrefix(a, "-") {
				image, bd = a, args[i+1:]
				i = len(args)
			}
		}
	}
	if data == "" || image == "" {
		return fail(125, "Error: no folder or no image")
	}
	for i, kv := range env {
		env[i] = strings.Replace(kv, "=/data/", "="+data+"/", 1)
	}
	cmd := exec.Command(filepath.Join(here, "inside-bd"), bd...) //nolint:gosec // the fake bd beside this program
	cmd.Dir, cmd.Env = data, env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if stdin { // as podman, which gives a container no standard input without -i
		cmd.Stdin = os.Stdin
	}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		return fail(126, "Error: %v", err)
	}
	return 0
}
