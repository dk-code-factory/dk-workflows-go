// This standalone executable is compiled once and copied into each test's own
// directory. Its adjacent JSON file carries all test-specific configuration.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func main() {
	executable, err := os.Executable()
	if err != nil {
		os.Exit(100)
	}
	data, err := os.ReadFile(executable + ".json")
	if err != nil {
		os.Exit(101)
	}
	var config map[string]string
	if json.Unmarshal(data, &config) != nil {
		os.Exit(102)
	}
	switch config["mode"] {
	case "metadata":
		appendMarker(config["marker"], "started\n")
		wait(config["stop"])
		if config["fail"] == "true" {
			os.Exit(1)
		}
	case "cargo":
		if len(os.Args) != 5 || (os.Args[1] != "build" && os.Args[1] != "test") || strings.Join(os.Args[2:], " ") != "--offline --locked --all-targets" || os.Getenv("CARGO_NET_OFFLINE") != "true" || os.Getenv("RUSTUP_AUTO_INSTALL") != "0" || os.Getenv("RUSTC_WRAPPER") != "" || os.Getenv("CARGO_TARGET_DIR") == "" {
			os.Exit(23)
		}
		appendMarker(config["marker"], os.Args[1]+"\n")
		_, _ = os.Stdout.WriteString("native cargo fixture completed\n")
	case "pipes":
		if isChild() {
			writePID(config["child"])
			wait(config["stop"])
			return
		}
		child := startChild()
		deadline := time.Now().Add(time.Second)
		for {
			if _, err := os.Stat(config["child"]); err == nil {
				break
			}
			if time.Now().After(deadline) {
				_ = child.Process.Kill()
				_ = child.Wait()
				os.Exit(5)
			}
			time.Sleep(time.Millisecond)
		}
		_, _ = os.Stdout.WriteString(strings.Repeat("o", 200000))
		_, _ = os.Stderr.WriteString(strings.Repeat("e", 200000))
	case "cargo-deadline":
		if isChild() {
			writePID(config["child"])
		} else {
			writePID(config["pid"])
			startChild()
		}
		wait(config["stop"])
	case "pid":
		if err := os.WriteFile(os.Args[1], []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			if len(os.Args) < 3 {
				os.Exit(2)
			}
			if os.WriteFile(os.Args[2], []byte("pid-write-failed"), 0600) != nil {
				os.Exit(3)
			}
		}
		forever()
	case "wait":
		if len(os.Args) > 1 && os.Args[1] == "exit" {
			return
		}
		forever()
	case "selected-controller":
		appendMarker(config["marker"], strings.Join(os.Args[1:], " ")+"\n")
		if len(os.Args) < 2 || os.Args[1] != "build" {
			os.Exit(99)
		}
		if _, err := os.Stat(config["replace"]); err == nil {
			path := executable + ".replacement"
			if os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700) != nil || os.Rename(path, executable) != nil {
				os.Exit(3)
			}
		}
	case "formatter":
		appendMarker(config["marker"], "run\n")
		delegate(config["delegate"])
	case "lossless":
		appendMarker(config["marker"], "run\n")
		if len(os.Args) < 2 {
			os.Exit(3)
		}
		if os.Args[1] == "list" {
			delegate(config["delegate"])
			return
		}
		mode, err := os.ReadFile(config["stream_mode"])
		if err != nil {
			os.Exit(5)
		}
		prefix := ""
		if os.Args[1] == "test" {
			prefix = "{\"Action\":\"run\",\"Test\":\"TestSelected\"}\n"
		}
		stdout, stderr := []byte(prefix), []byte{}
		if string(mode) == "invalid" {
			stdout = append(stdout, 0xff)
			stderr = []byte{0xfe, 0xff}
		} else {
			stdout = append(stdout, []byte(strings.Repeat("a", 65535-len(prefix))+"€")...)
			stderr = []byte(strings.Repeat("b", 65535) + "€")
		}
		_, _ = os.Stdout.Write(stdout)
		_, _ = os.Stderr.Write(stderr)
		if os.Args[1] == "test" {
			_, _ = os.Stdout.WriteString("\n{\"Action\":\"pass\",\"Test\":\"TestSelected\"}\n")
		}
	default:
		os.Exit(103)
	}
}

func appendMarker(path, text string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(2)
	}
	if _, err := file.WriteString(text); err != nil {
		os.Exit(2)
	}
	_ = file.Close()
}

func writePID(path string) {
	if os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
		os.Exit(4)
	}
}

func wait(path string) {
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func forever() {
	for {
		time.Sleep(time.Second)
	}
}

func isChild() bool { return len(os.Args) > 1 && os.Args[1] == "child" }

func startChild() *exec.Cmd {
	child := exec.Command(os.Args[0], "child")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if child.Start() != nil {
		os.Exit(5)
	}
	return child
}

func delegate(tool string) {
	command := exec.Command(tool, os.Args[1:]...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if command.Run() != nil {
		os.Exit(3)
	}
}
